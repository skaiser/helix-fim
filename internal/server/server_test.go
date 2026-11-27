package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.com/theinfinite3/helix-fim/internal/fim"
	"gitlab.com/theinfinite3/helix-fim/internal/rpc"
)

type fakeLlama struct {
	mu       sync.Mutex
	requests []fim.Request
	content  string
	delay    time.Duration
}

func (fake *fakeLlama) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	var body fim.Request
	_ = json.NewDecoder(request.Body).Decode(&body)
	fake.mu.Lock()
	fake.requests = append(fake.requests, body)
	content, delay := fake.content, fake.delay
	fake.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	_ = json.NewEncoder(writer).Encode(map[string]any{"content": content})
}

func (fake *fakeLlama) snapshot() []fim.Request {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]fim.Request(nil), fake.requests...)
}

type session struct {
	t      *testing.T
	server *Server
	client *rpc.Conn
	writer io.WriteCloser
	done   chan error
	nextID int
}

func startSession(t *testing.T) *session {
	t.Helper()
	serverReader, clientWriter := io.Pipe()
	clientReader, serverWriter := io.Pipe()
	logger := log.New(io.Discard, "", 0)
	if testing.Verbose() {
		logger = log.New(os.Stderr, "server: ", 0)
	}
	server := New(rpc.NewConn(serverReader, serverWriter), logger, Options{Random: rand.New(rand.NewSource(1))})
	current := &session{t: t, server: server, client: rpc.NewConn(clientReader, io.Discard), writer: clientWriter, done: make(chan error, 1)}
	go func() {
		current.done <- server.Run()
		serverWriter.Close()
	}()
	t.Cleanup(func() {
		clientWriter.Close()
		select {
		case <-current.done:
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	return current
}

func (current *session) send(id int, method string, params any) {
	current.t.Helper()
	message := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if id != 0 {
		message["id"] = id
	}
	body, err := json.Marshal(message)
	if err != nil {
		current.t.Fatal(err)
	}
	if _, err := fmt.Fprintf(current.writer, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		current.t.Fatal(err)
	}
}

func (current *session) request(method string, params any) *rpc.Message {
	current.t.Helper()
	current.nextID++
	current.send(current.nextID, method, params)
	return current.response(current.nextID)
}

func (current *session) response(id int) *rpc.Message {
	current.t.Helper()
	for {
		message, err := current.client.Read()
		if err != nil {
			current.t.Fatalf("reading response %d: %v", id, err)
		}
		if string(message.ID) == fmt.Sprint(id) {
			return message
		}
	}
}

func fileURI(path string) string {
	return "file://" + filepath.ToSlash(path)
}

func (current *session) initialize(dir string, llamaURL string, extra map[string]any) {
	current.t.Helper()
	options := map[string]any{
		"endpoints":      []map[string]any{{"name": "rtx", "url": llamaURL, "model": "fim"}},
		"ring_update_ms": 0,
	}
	for key, value := range extra {
		options[key] = value
	}
	reply := current.request("initialize", map[string]any{
		"rootUri":               fileURI(dir),
		"capabilities":          map[string]any{"general": map[string]any{"positionEncodings": []string{"utf-8", "utf-32", "utf-16"}}},
		"initializationOptions": options,
	})
	var result struct {
		Capabilities struct {
			PositionEncoding string `json:"positionEncoding"`
			TextDocumentSync struct {
				Change int `json:"change"`
			} `json:"textDocumentSync"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		current.t.Fatal(err)
	}
	if result.Capabilities.PositionEncoding != "utf-8" || result.Capabilities.TextDocumentSync.Change != 1 {
		current.t.Fatalf("initialize result = %s", reply.Result)
	}
	current.send(0, "initialized", map[string]any{})
}

func (current *session) open(path string, text string) {
	current.send(0, "textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path), "languageId": "go", "version": 1, "text": text},
	})
}

type itemResult struct {
	IsIncomplete bool `json:"isIncomplete"`
	Items        []struct {
		Label      string `json:"label"`
		Detail     string `json:"detail"`
		FilterText string `json:"filterText"`
		TextEdit   struct {
			Range struct {
				Start struct{ Line, Character int } `json:"start"`
				End   struct{ Line, Character int } `json:"end"`
			} `json:"range"`
			NewText string `json:"newText"`
		} `json:"textEdit"`
	} `json:"items"`
}

func (current *session) complete(path string, line int, character int) itemResult {
	current.t.Helper()
	reply := current.request("textDocument/completion", map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path)},
		"position":     map[string]any{"line": line, "character": character},
	})
	if reply.Error != nil {
		current.t.Fatalf("completion error: %+v", reply.Error)
	}
	var result itemResult
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		current.t.Fatal(err)
	}
	return result
}

const mainGo = "package main\n\nfunc add(first int, second int) int {\n\treturn fir\n}\n"

func TestCompletionEndToEnd(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.go")
	siblingText := "package main\n\ntype Point struct {\n\tX int\n\tY int\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "point.go"), []byte(siblingText), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("a\nb\nc\nd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	llama := &fakeLlama{content: "st + second"}
	llamaServer := httptest.NewServer(llama)
	defer llamaServer.Close()

	current := startSession(t)
	current.initialize(dir, llamaServer.URL, nil)
	current.open(mainPath, mainGo)

	result := current.complete(mainPath, 3, len("\treturn fir"))
	if len(result.Items) != 1 || !result.IsIncomplete {
		t.Fatalf("result = %+v", result)
	}
	item := result.Items[0]
	if item.TextEdit.NewText != "first + second" || item.TextEdit.Range.Start.Character != 8 || item.TextEdit.Range.End.Character != 11 {
		t.Fatalf("text edit = %+v", item.TextEdit)
	}
	if item.Label != "first + second" || item.FilterText != "first + second" || !strings.Contains(item.Detail, "rtx") {
		t.Fatalf("item = %+v", item)
	}

	requests := llama.snapshot()
	sent := requests[0]
	if sent.Model != "fim" || sent.Prompt != "\treturn fir" || sent.NIndent != 1 ||
		sent.InputPrefix != "package main\n\nfunc add(first int, second int) int {\n" || sent.InputSuffix != "\n}\n\n" {
		t.Fatalf("request = %+v", sent)
	}

	current.server.updateRing(0)
	deadline := time.Now().Add(3 * time.Second)
	for len(llama.snapshot()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	requests = llama.snapshot()
	if len(requests) < 2 {
		t.Fatal("no warmup request after the ring changed")
	}
	warmup := requests[1]
	if warmup.NPredict != 0 || len(warmup.InputExtra) == 0 {
		t.Fatalf("warmup = %+v", warmup)
	}
	extra := warmup.InputExtra
	for _, chunk := range extra {
		if strings.HasSuffix(chunk.Filename, ".txt") {
			t.Fatalf("only files with the same extension are context: %+v", chunk)
		}
	}
	foundSibling := false
	for _, chunk := range extra {
		if chunk.Filename == "point.go" && strings.Contains(chunk.Text, "type Point struct") {
			foundSibling = true
		}
	}
	if !foundSibling {
		t.Fatalf("the sibling file in the package should be extra context: %+v", extra)
	}

	cached := current.complete(mainPath, 3, len("\treturn fir"))
	if len(cached.Items) != 1 || !strings.Contains(cached.Items[0].Detail, "cache") {
		t.Fatalf("second completion should come from the cache: %+v", cached)
	}
	if count := len(llama.snapshot()); count != 2 {
		t.Fatalf("the cache hit must not reach llama-server, requests = %d", count)
	}
}

func TestBlankLineReplacesTheIndentation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	llama := &fakeLlama{content: "\treturn first + second\n}\n"}
	llamaServer := httptest.NewServer(llama)
	defer llamaServer.Close()

	current := startSession(t)
	current.initialize(dir, llamaServer.URL, map[string]any{"same_dir_files": false})
	current.open(path, "func add(first int, second int) int {\n\t\n}\n")
	result := current.complete(path, 1, 1)
	if len(result.Items) != 1 {
		t.Fatalf("result = %+v", result)
	}
	edit := result.Items[0].TextEdit
	if edit.NewText != "\treturn first + second" || edit.Range.Start.Character != 0 || edit.Range.End.Character != 1 {
		t.Fatalf("edit = %+v", edit)
	}
	if sent := llama.snapshot()[0]; sent.Prompt != "" || sent.NIndent != 0 {
		t.Fatalf("a blank line is sent as empty: %+v", sent)
	}
}

func TestSkipsMidLineUnlessInvoked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	llama := &fakeLlama{content: "x"}
	llamaServer := httptest.NewServer(llama)
	defer llamaServer.Close()

	current := startSession(t)
	current.initialize(dir, llamaServer.URL, map[string]any{"same_dir_files": false})
	current.open(path, "value := compute(first, second, third)\n")
	if result := current.complete(path, 0, len("value := ")); len(result.Items) != 0 || len(llama.snapshot()) != 0 {
		t.Fatalf("long text after the cursor: no automatic request, got %+v", result)
	}
	reply := current.request("textDocument/completion", map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path)},
		"position":     map[string]any{"line": 0, "character": len("value := ")},
		"context":      map[string]any{"triggerKind": 1},
	})
	if reply.Error != nil || len(llama.snapshot()) != 1 {
		t.Fatalf("Ctrl-x (invoked) must still ask: %+v", reply)
	}
}

func TestNewerCompletionCancelsOlder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	llama := &fakeLlama{content: "st", delay: 300 * time.Millisecond}
	llamaServer := httptest.NewServer(llama)
	defer llamaServer.Close()

	current := startSession(t)
	current.initialize(dir, llamaServer.URL, map[string]any{"same_dir_files": false})
	current.open(path, mainGo)
	position := map[string]any{"line": 3, "character": len("\treturn fir")}
	params := map[string]any{"textDocument": map[string]any{"uri": fileURI(path)}, "position": position}
	current.send(100, "textDocument/completion", params)
	time.Sleep(20 * time.Millisecond)
	current.send(101, "textDocument/completion", params)

	replies := map[string]*rpc.Message{}
	for len(replies) < 2 {
		message, err := current.client.Read()
		if err != nil {
			t.Fatal(err)
		}
		replies[string(message.ID)] = message
	}
	if replies["100"].Error == nil || replies["100"].Error.Code != rpc.CodeRequestCancelled {
		t.Fatalf("older request = %+v", replies["100"])
	}
	if replies["101"].Error != nil {
		t.Fatalf("newer request = %+v", replies["101"].Error)
	}
}

func TestDidChangeAndLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	llama := &fakeLlama{content: "second"}
	llamaServer := httptest.NewServer(llama)
	defer llamaServer.Close()

	current := startSession(t)
	current.initialize(dir, llamaServer.URL, map[string]any{"same_dir_files": false})
	current.open(path, "a\n")
	current.send(0, "textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": fileURI(path), "version": 2},
		"contentChanges": []map[string]any{{"text": "package main\n\nvar total = first + \n"}},
	})
	result := current.complete(path, 2, len("var total = first + "))
	if len(result.Items) != 1 || result.Items[0].TextEdit.NewText != "second" {
		t.Fatalf("completion after didChange = %+v", result)
	}

	if reply := current.request("textDocument/hover", map[string]any{}); reply.Error == nil || reply.Error.Code != rpc.CodeMethodNotFound {
		t.Fatalf("unsupported request = %+v", reply)
	}
	if reply := current.request("shutdown", nil); reply.Error != nil {
		t.Fatalf("shutdown = %+v", reply.Error)
	}
	current.send(0, "exit", nil)
	select {
	case err := <-current.done:
		if err != nil {
			t.Fatal(err)
		}
		current.done <- nil
	case <-time.After(3 * time.Second):
		t.Fatal("exit did not stop the server")
	}
	if !current.server.ExitedCleanly() {
		t.Fatal("shutdown before exit is a clean exit")
	}
}
