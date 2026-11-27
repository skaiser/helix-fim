package rpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func frame(body string) string {
	return "Content-Length: " + itoa(len(body)) + "\r\n\r\n" + body
}

func itoa(value int) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestReadsFramedMessages(t *testing.T) {
	first := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	second := `{"jsonrpc":"2.0","method":"initialized","params":{}}`
	input := frame(first) + "Content-Type: application/vscode-jsonrpc; charset=utf-8\r\n" + frame(second)
	conn := NewConn(strings.NewReader(input), io.Discard)

	message, err := conn.Read()
	if err != nil {
		t.Fatal(err)
	}
	if message.Method != "initialize" || string(message.ID) != "1" || !message.IsRequest() {
		t.Fatalf("first message = %+v", message)
	}
	message, err = conn.Read()
	if err != nil {
		t.Fatal(err)
	}
	if message.Method != "initialized" || message.IsRequest() {
		t.Fatalf("second message = %+v", message)
	}
	if _, err := conn.Read(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestBodyWithMultibyteText(t *testing.T) {
	body := `{"jsonrpc":"2.0","method":"x","params":{"text":"héllo 😀"}}`
	conn := NewConn(strings.NewReader(frame(body)), io.Discard)
	message, err := conn.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(message.Params), "héllo 😀") {
		t.Fatalf("params = %s", message.Params)
	}
}

func TestWritesResponses(t *testing.T) {
	var output bytes.Buffer
	conn := NewConn(strings.NewReader(""), &output)
	if err := conn.Reply(json.RawMessage("7"), nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.ReplyError(json.RawMessage("8"), CodeRequestCancelled, "cancelled"); err != nil {
		t.Fatal(err)
	}

	reader := NewConn(&output, io.Discard)
	reply, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	if string(reply.ID) != "7" || string(reply.Result) != "" && string(reply.Result) != "null" {
		t.Fatalf("reply = %+v", reply)
	}
	failure, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	if failure.Error == nil || failure.Error.Code != CodeRequestCancelled {
		t.Fatalf("error reply = %+v", failure)
	}
}

func TestNullResultIsPresent(t *testing.T) {
	var output bytes.Buffer
	conn := NewConn(strings.NewReader(""), &output)
	if err := conn.Reply(json.RawMessage("1"), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"result":null`) {
		t.Fatalf("a successful response must carry a result: %s", output.String())
	}
}
