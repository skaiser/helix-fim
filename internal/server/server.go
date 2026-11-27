// Package server is the language server: it tracks open documents and answers
// textDocument/completion with a fill-in-the-middle completion from llama-server.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"gitlab.com/theinfinite3/helix-fim/internal/fim"
	"gitlab.com/theinfinite3/helix-fim/internal/rpc"
	"gitlab.com/theinfinite3/helix-fim/internal/textdoc"
)

// Version is set at build time with -ldflags "-X .../server.Version=...".
var Version = "dev"

// LSP completion trigger kinds.
const triggerInvoked = 1

// Options are hooks for tests.
type Options struct {
	Random *rand.Rand
	Now    func() time.Time
}

// Server is one language server session.
type Server struct {
	conn   *rpc.Conn
	logger *log.Logger
	random *rand.Rand
	now    func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu           sync.Mutex
	config       Config
	encoding     string
	root         string
	docs         map[string]*textdoc.Document
	seenDirs     map[string]bool
	inflight     map[string]context.CancelFunc
	activeCancel context.CancelFunc
	lastActivity time.Time
	shutdown     bool
	initialized  bool

	client  *fim.Client
	ring    *fim.Ring
	cache   *fim.Cache
	warming atomic.Bool
}

// New creates a server on conn.
func New(conn *rpc.Conn, logger *log.Logger, options Options) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	server := &Server{
		conn:     conn,
		logger:   logger,
		random:   options.Random,
		now:      options.Now,
		ctx:      ctx,
		cancel:   cancel,
		config:   DefaultConfig(),
		encoding: textdoc.EncodingUTF16,
		docs:     map[string]*textdoc.Document{},
		seenDirs: map[string]bool{},
		inflight: map[string]context.CancelFunc{},
	}
	if server.random == nil {
		server.random = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	if server.now == nil {
		server.now = time.Now
	}
	return server
}

// Run serves until the client sends exit or closes the stream. It returns an error only
// for a broken stream.
func (server *Server) Run() error {
	defer func() {
		server.cancel()
		server.wg.Wait()
	}()
	for {
		message, err := server.conn.Read()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if message.Method == "exit" {
			return nil
		}
		server.handle(message)
	}
}

// ExitedCleanly reports whether shutdown came before exit (the LSP exit code rule).
func (server *Server) ExitedCleanly() bool {
	server.mu.Lock()
	defer server.mu.Unlock()
	return server.shutdown
}

func (server *Server) handle(message *rpc.Message) {
	switch message.Method {
	case "initialize":
		server.initialize(message)
	case "initialized":
		server.startRingUpdates()
	case "shutdown":
		server.mu.Lock()
		server.shutdown = true
		server.mu.Unlock()
		server.reply(message.ID, nil)
	case "textDocument/didOpen":
		server.didOpen(message.Params)
	case "textDocument/didChange":
		server.didChange(message.Params)
	case "textDocument/didSave":
		server.pickAroundLastEdit(message.Params, false)
	case "textDocument/didClose":
		server.pickAroundLastEdit(message.Params, true)
	case "textDocument/completion":
		server.completion(message)
	case "$/cancelRequest":
		server.cancelRequest(message.Params)
	default:
		if message.IsRequest() {
			server.replyError(message.ID, rpc.CodeMethodNotFound, "method not supported: "+message.Method)
		}
	}
}

func (server *Server) reply(id json.RawMessage, result any) {
	if err := server.conn.Reply(id, result); err != nil {
		server.logger.Printf("writing response: %v", err)
	}
}

func (server *Server) replyError(id json.RawMessage, code int, text string) {
	if err := server.conn.ReplyError(id, code, text); err != nil {
		server.logger.Printf("writing error response: %v", err)
	}
}

func (server *Server) debugf(format string, args ...any) {
	server.mu.Lock()
	debug := server.config.Debug
	server.mu.Unlock()
	if debug {
		server.logger.Printf(format, args...)
	}
}

type initializeParams struct {
	RootURI          string `json:"rootUri"`
	RootPath         string `json:"rootPath"`
	WorkspaceFolders []struct {
		URI string `json:"uri"`
	} `json:"workspaceFolders"`
	Capabilities struct {
		General struct {
			PositionEncodings []string `json:"positionEncodings"`
		} `json:"general"`
	} `json:"capabilities"`
	InitializationOptions json.RawMessage `json:"initializationOptions"`
}

func (server *Server) initialize(message *rpc.Message) {
	var params initializeParams
	if err := json.Unmarshal(message.Params, &params); err != nil {
		server.replyError(message.ID, rpc.CodeInvalidParams, err.Error())
		return
	}
	config, err := ParseConfig(params.InitializationOptions)
	if err != nil {
		server.logger.Printf("%v (using the defaults)", err)
	}

	encoding := textdoc.EncodingUTF16
	for _, offered := range params.Capabilities.General.PositionEncodings {
		if offered == textdoc.EncodingUTF8 {
			encoding = textdoc.EncodingUTF8
			break
		}
	}

	root := uriToPath(params.RootURI)
	if root == "" && len(params.WorkspaceFolders) > 0 {
		root = uriToPath(params.WorkspaceFolders[0].URI)
	}
	if root == "" {
		root = params.RootPath
	}

	server.mu.Lock()
	server.config = config
	server.encoding = encoding
	server.root = root
	server.initialized = true
	server.mu.Unlock()

	server.client = fim.NewClient(config.Endpoints,
		time.Duration(config.TimeoutMs)*time.Millisecond,
		time.Duration(config.RetryAfterMs)*time.Millisecond)
	server.ring = fim.NewRing(config.RingChunks, config.RingChunkSize, server.random)
	server.cache = fim.NewCache(config.CacheEntries)

	completionProvider := map[string]any{"resolveProvider": false}
	if len(config.TriggerCharacters) > 0 {
		completionProvider["triggerCharacters"] = config.TriggerCharacters
	}
	server.reply(message.ID, map[string]any{
		"capabilities": map[string]any{
			"positionEncoding": encoding,
			"textDocumentSync": map[string]any{
				"openClose": true,
				"change":    1,
				"save":      map[string]any{"includeText": false},
			},
			"completionProvider": completionProvider,
		},
		"serverInfo": map[string]any{"name": "helix-fim", "version": Version},
	})
	names := make([]string, 0, len(config.Endpoints))
	for _, endpoint := range config.Endpoints {
		names = append(names, endpoint.Name+"="+endpoint.URL)
	}
	server.logger.Printf("helix-fim %s: encoding %s, root %q, endpoints %s", Version, encoding, root, strings.Join(names, ", "))
}

type textDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

type textDocumentIdentifier struct {
	URI string `json:"uri"`
}

func (server *Server) didOpen(raw json.RawMessage) {
	var params struct {
		TextDocument textDocumentItem `json:"textDocument"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || !server.isInitialized() {
		return
	}
	item := params.TextDocument
	server.mu.Lock()
	server.docs[item.URI] = &textdoc.Document{URI: item.URI, LanguageID: item.LanguageID, Version: item.Version, Text: item.Text}
	server.mu.Unlock()
	server.ring.Pick(server.displayName(item.URI), textdoc.SplitLines(item.Text), true)
}

func (server *Server) didChange(raw json.RawMessage) {
	var params struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Version int    `json:"version"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Range *textdoc.Range `json:"range"`
			Text  string         `json:"text"`
		} `json:"contentChanges"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	doc, found := server.docs[params.TextDocument.URI]
	if !found {
		return
	}
	before := doc.Text
	for _, change := range params.ContentChanges {
		doc.Text = textdoc.ApplyChange(doc.Text, change.Range, change.Text, server.encoding)
	}
	doc.Version = params.TextDocument.Version
	if line := textdoc.FirstDifferentLine(before, doc.Text); line >= 0 {
		doc.LastEditLine = line
	}
	server.lastActivity = server.now()
}

// pickAroundLastEdit queues the code around the last edit of a saved or closed file as
// extra context (what you just worked on is likely what you'll reference next).
func (server *Server) pickAroundLastEdit(raw json.RawMessage, closing bool) {
	var params struct {
		TextDocument textDocumentIdentifier `json:"textDocument"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || !server.isInitialized() {
		return
	}
	server.mu.Lock()
	doc, found := server.docs[params.TextDocument.URI]
	var text string
	var lastEdit int
	if found {
		text = doc.Text
		lastEdit = doc.LastEditLine
	}
	if closing {
		delete(server.docs, params.TextDocument.URI)
	}
	chunkSize := server.config.RingChunkSize
	server.mu.Unlock()
	if !found {
		return
	}
	lines := textdoc.SplitLines(text)
	server.ring.Pick(server.displayName(params.TextDocument.URI), window(lines, lastEdit, chunkSize), true)
}

func (server *Server) cancelRequest(raw json.RawMessage) {
	var params struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return
	}
	server.mu.Lock()
	cancel, found := server.inflight[string(params.ID)]
	server.mu.Unlock()
	if found {
		cancel()
	}
}

func (server *Server) isInitialized() bool {
	server.mu.Lock()
	defer server.mu.Unlock()
	return server.initialized
}

type completionParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     textdoc.Position       `json:"position"`
	Context      *struct {
		TriggerKind int `json:"triggerKind"`
	} `json:"context"`
}

type completionList struct {
	IsIncomplete bool             `json:"isIncomplete"`
	Items        []completionItem `json:"items"`
}

type completionItem struct {
	Label            string        `json:"label"`
	Kind             int           `json:"kind"`
	Detail           string        `json:"detail,omitempty"`
	Documentation    *markupString `json:"documentation,omitempty"`
	SortText         string        `json:"sortText"`
	FilterText       string        `json:"filterText"`
	InsertTextFormat int           `json:"insertTextFormat"`
	TextEdit         textEdit      `json:"textEdit"`
}

type markupString struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type textEdit struct {
	Range   textdoc.Range `json:"range"`
	NewText string        `json:"newText"`
}

func emptyList() completionList {
	return completionList{IsIncomplete: true, Items: []completionItem{}}
}

// completion runs in its own goroutine. A newer completion request cancels the older one:
// only the completion at the current cursor is worth waiting for.
func (server *Server) completion(message *rpc.Message) {
	if !server.isInitialized() {
		server.replyError(message.ID, rpc.CodeInvalidRequest, "not initialized")
		return
	}
	var params completionParams
	if err := json.Unmarshal(message.Params, &params); err != nil {
		server.replyError(message.ID, rpc.CodeInvalidParams, err.Error())
		return
	}

	key := string(message.ID)
	ctx, cancel := context.WithCancel(server.ctx)
	server.mu.Lock()
	if server.activeCancel != nil {
		server.activeCancel()
	}
	server.activeCancel = cancel
	server.inflight[key] = cancel
	server.lastActivity = server.now()
	server.mu.Unlock()

	server.wg.Add(1)
	go func() {
		defer server.wg.Done()
		defer func() {
			server.mu.Lock()
			delete(server.inflight, key)
			server.mu.Unlock()
			cancel()
		}()
		list, err := server.complete(ctx, params)
		if ctx.Err() != nil {
			server.replyError(message.ID, rpc.CodeRequestCancelled, "cancelled")
			return
		}
		if err != nil {
			server.logger.Printf("completion: %v", err)
			server.reply(message.ID, emptyList())
			return
		}
		server.reply(message.ID, list)
	}()
}

func (server *Server) complete(ctx context.Context, params completionParams) (completionList, error) {
	server.mu.Lock()
	doc, found := server.docs[params.TextDocument.URI]
	var text, languageID string
	if found {
		text = doc.Text
		languageID = doc.LanguageID
	}
	config := server.config
	encoding := server.encoding
	server.mu.Unlock()
	if !found {
		return emptyList(), nil
	}

	lines := textdoc.SplitLines(text)
	lineIndex := params.Position.Line
	if lineIndex < 0 || lineIndex >= len(lines) {
		return emptyList(), nil
	}
	column := textdoc.ColumnToByte(lines[lineIndex], params.Position.Character, encoding)
	local := fim.BuildLocal(lines, lineIndex, column, config.PrefixLines, config.SuffixLines)

	manual := params.Context != nil && params.Context.TriggerKind == triggerInvoked
	if !manual && len(strings.TrimSpace(local.LineCurSuffix)) > config.MaxLineSuffix {
		server.debugf("skip: %d characters after the cursor", len(strings.TrimSpace(local.LineCurSuffix)))
		return emptyList(), nil
	}

	content, cached := server.cache.Lookup(local.Prefix, local.Middle, local.Suffix, 128)
	detail := "helix-fim · cache"
	if !cached {
		server.gatherContext(params.TextDocument.URI, lines, lineIndex, config)
		server.ring.EvictSimilar(window(lines, lineIndex, config.RingChunkSize), 0.5)
		request := fim.Request{
			InputPrefix:   local.Prefix,
			InputSuffix:   local.Suffix,
			InputExtra:    server.ring.Extra(),
			Prompt:        local.Middle,
			NPredict:      config.Predict,
			NIndent:       local.Indent,
			TopK:          40,
			TopP:          0.90,
			Samplers:      []string{"top_k", "top_p", "infill"},
			Stop:          config.Stop,
			CachePrompt:   true,
			TMaxPromptMs:  config.MaxPromptMs,
			TMaxPredictMs: config.MaxPredictMs,
			ResponseFields: []string{"content", "timings/prompt_n", "timings/prompt_ms",
				"timings/predicted_n", "timings/predicted_ms", "tokens_cached"},
		}
		result, err := server.client.Infill(ctx, request)
		if err != nil {
			return emptyList(), err
		}
		content = result.Content
		server.cache.Put(local.Prefix, local.Middle, local.Suffix, content)
		detail = "helix-fim · " + result.Endpoint + " · " + result.Duration.Round(time.Millisecond).String()
		server.debugf("completion from %s in %s, %d extra chunks, prompt %d tokens (%d cached)",
			result.Endpoint, result.Duration.Round(time.Millisecond), len(request.InputExtra), result.PromptTokens, result.CachedTokens)
	}

	cleaned := fim.Clean(content, local)
	if cleaned == "" {
		return emptyList(), nil
	}
	item := buildItem(local, cleaned, lineIndex, encoding, languageID, detail)
	return completionList{IsIncomplete: true, Items: []completionItem{item}}, nil
}

// buildItem turns a completion into one menu entry. The edit starts at the beginning of
// the word being typed so Helix's fuzzy filter matches it, or at column 0 on a blank line
// (the completion then brings its own indentation).
func buildItem(local fim.Local, content string, lineIndex int, encoding string, languageID string, detail string) completionItem {
	startByte := wordStart(local.LineCurPrefix)
	endByte := len(local.LineCurPrefix)
	newText := local.LineCurPrefix[startByte:] + content
	if local.BlankLine {
		startByte = 0
		endByte = len(local.LineCur)
		newText = content
	}

	label := ""
	for _, line := range strings.Split(newText, "\n") {
		if strings.TrimSpace(line) != "" {
			label = strings.TrimSpace(line)
			break
		}
	}
	if runes := []rune(label); len(runes) > 80 {
		label = string(runes[:80]) + "…"
	}
	if strings.Contains(strings.TrimRight(newText, "\n"), "\n") {
		label += " ⏎…"
	}
	filterText := strings.TrimLeft(strings.SplitN(newText, "\n", 2)[0], " \t")
	if filterText == "" {
		filterText = label
	}

	return completionItem{
		Label:            label,
		Kind:             1,
		Detail:           detail,
		Documentation:    &markupString{Kind: "markdown", Value: "```" + languageID + "\n" + newText + "\n```"},
		SortText:         "0000",
		FilterText:       filterText,
		InsertTextFormat: 1,
		TextEdit: textEdit{
			Range: textdoc.Range{
				Start: textdoc.Position{Line: lineIndex, Character: textdoc.ByteToColumn(local.LineCur, startByte, encoding)},
				End:   textdoc.Position{Line: lineIndex, Character: textdoc.ByteToColumn(local.LineCur, endByte, encoding)},
			},
			NewText: newText,
		},
	}
}

func wordStart(text string) int {
	start := len(text)
	for start > 0 {
		char, size := utf8.DecodeLastRuneInString(text[:start])
		if !(char == '_' || unicode.IsLetter(char) || unicode.IsDigit(char)) {
			break
		}
		start -= size
	}
	return start
}

// gatherContext queues extra context for this request: code from the same file outside
// the local window, and (once per directory) sibling files with the same extension. In Go
// those are the other files of the package, which define the types you're using.
func (server *Server) gatherContext(uri string, lines []string, lineIndex int, config Config) {
	name := server.displayName(uri)
	aboveEnd := max(0, lineIndex-config.PrefixLines)
	if above := lines[max(0, lineIndex-config.RingScope):aboveEnd]; len(above) > 0 {
		server.ring.Pick(name, above, false)
	}
	belowStart := min(len(lines), lineIndex+config.SuffixLines)
	if below := lines[belowStart:min(len(lines), belowStart+config.RingChunkSize)]; len(below) > 0 {
		server.ring.Pick(name, below, false)
	}

	path := uriToPath(uri)
	if !config.SameDirFiles || path == "" {
		return
	}
	dir := filepath.Dir(path)
	server.mu.Lock()
	seen := server.seenDirs[dir]
	server.seenDirs[dir] = true
	openPaths := map[string]bool{}
	for openURI := range server.docs {
		openPaths[uriToPath(openURI)] = true
	}
	server.mu.Unlock()
	if seen {
		return
	}
	for _, sibling := range siblingFiles(dir, path, openPaths, config) {
		content, err := os.ReadFile(sibling)
		if err != nil {
			continue
		}
		server.ring.Pick(server.pathDisplayName(sibling), textdoc.SplitLines(string(content)), false)
	}
}

func siblingFiles(dir string, current string, skip map[string]bool, config Config) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	extension := filepath.Ext(current)
	type candidate struct {
		path     string
		modified time.Time
	}
	candidates := []candidate{}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() || path == current || skip[path] || filepath.Ext(entry.Name()) != extension {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > int64(config.MaxFileBytes) {
			continue
		}
		candidates = append(candidates, candidate{path: path, modified: info.ModTime()})
	}
	sort.Slice(candidates, func(first, second int) bool {
		return candidates[first].modified.After(candidates[second].modified)
	})
	paths := []string{}
	for index := 0; index < len(candidates) && index < config.SameDirMaxFiles; index++ {
		paths = append(paths, candidates[index].path)
	}
	return paths
}

// startRingUpdates moves queued chunks into the ring once the user is idle, and warms
// llama-server's prompt cache after each change.
func (server *Server) startRingUpdates() {
	server.mu.Lock()
	interval := time.Duration(server.config.RingUpdateMs) * time.Millisecond
	idle := time.Duration(server.config.RingIdleMs) * time.Millisecond
	ready := server.initialized && interval > 0
	server.mu.Unlock()
	if !ready {
		return
	}
	server.wg.Add(1)
	go func() {
		defer server.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-server.ctx.Done():
				return
			case <-ticker.C:
				server.updateRing(idle)
			}
		}
	}()
}

func (server *Server) updateRing(idle time.Duration) {
	server.mu.Lock()
	quiet := server.now().Sub(server.lastActivity) >= idle
	server.mu.Unlock()
	if !quiet || server.warming.Load() || !server.ring.Promote() {
		return
	}
	server.warming.Store(true)
	extra := server.ring.Extra()
	server.wg.Add(1)
	go func() {
		defer server.wg.Done()
		defer server.warming.Store(false)
		ctx, cancel := context.WithTimeout(server.ctx, 60*time.Second)
		defer cancel()
		if err := server.client.Warmup(ctx, extra); err != nil && server.ctx.Err() == nil {
			server.debugf("warmup: %v", err)
		}
	}()
}

func window(lines []string, center int, size int) []string {
	start := max(0, center-size/2)
	end := min(len(lines), center+size/2)
	if start >= end {
		return nil
	}
	return lines[start:end]
}

func uriToPath(uri string) string {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" {
		return ""
	}
	return filepath.FromSlash(parsed.Path)
}

func (server *Server) displayName(uri string) string {
	path := uriToPath(uri)
	if path == "" {
		return uri
	}
	return server.pathDisplayName(path)
}

func (server *Server) pathDisplayName(path string) string {
	server.mu.Lock()
	root := server.root
	server.mu.Unlock()
	if root != "" {
		if relative, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(relative, "..") {
			return filepath.ToSlash(relative)
		}
	}
	return filepath.Base(path)
}
