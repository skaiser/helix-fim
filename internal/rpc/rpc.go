// Package rpc reads and writes JSON-RPC 2.0 messages with the LSP base protocol framing
// (a Content-Length header, a blank line, then the JSON body).
package rpc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// Error codes from the JSON-RPC and LSP specifications.
const (
	CodeParseError       = -32700
	CodeInvalidRequest   = -32600
	CodeMethodNotFound   = -32601
	CodeInvalidParams    = -32602
	CodeInternalError    = -32603
	CodeRequestCancelled = -32800
)

// Message is any incoming message: a request (ID and Method), a notification (Method only)
// or a response (ID and Result or Error).
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *ResponseError  `json:"error,omitempty"`
}

// IsRequest reports whether the message expects a response.
func (message *Message) IsRequest() bool {
	return len(message.ID) > 0 && message.Method != ""
}

// ResponseError is the error object of a failed response.
type ResponseError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type resultResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type errorResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   ResponseError   `json:"error"`
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// Conn is one LSP connection. Read must be called from a single goroutine; the write
// methods are safe for concurrent use.
type Conn struct {
	reader  *bufio.Reader
	writer  io.Writer
	writeMu sync.Mutex
}

// NewConn wraps a reader (the client's stdout, our stdin) and a writer (our stdout).
func NewConn(reader io.Reader, writer io.Writer) *Conn {
	return &Conn{reader: bufio.NewReaderSize(reader, 64*1024), writer: writer}
}

// Read returns the next message. It returns io.EOF when the client closed the stream.
func (conn *Conn) Read() (*Message, error) {
	contentLength := -1
	for {
		line, err := conn.reader.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && line == "" {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("reading header: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if contentLength >= 0 {
				break
			}
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			length, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || length < 0 {
				return nil, fmt.Errorf("invalid Content-Length %q", value)
			}
			contentLength = length
		}
	}

	body := make([]byte, contentLength)
	if _, err := io.ReadFull(conn.reader, body); err != nil {
		return nil, fmt.Errorf("reading body: %w", err)
	}
	var message Message
	if err := json.Unmarshal(body, &message); err != nil {
		return nil, fmt.Errorf("decoding message: %w", err)
	}
	return &message, nil
}

// Reply sends a successful response. A nil result is sent as JSON null.
func (conn *Conn) Reply(id json.RawMessage, result any) error {
	return conn.write(resultResponse{JSONRPC: "2.0", ID: id, Result: result})
}

// ReplyError sends an error response.
func (conn *Conn) ReplyError(id json.RawMessage, code int, text string) error {
	return conn.write(errorResponse{JSONRPC: "2.0", ID: id, Error: ResponseError{Code: code, Message: text}})
}

// Notify sends a notification to the client.
func (conn *Conn) Notify(method string, params any) error {
	return conn.write(notification{JSONRPC: "2.0", Method: method, Params: params})
}

func (conn *Conn) write(value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	conn.writeMu.Lock()
	defer conn.writeMu.Unlock()
	if _, err := fmt.Fprintf(conn.writer, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	_, err = conn.writer.Write(body)
	return err
}
