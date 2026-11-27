package fim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Endpoint is one llama-server (or llama-swap) to send /infill requests to.
type Endpoint struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Model     string `json:"model"`
	APIKeyEnv string `json:"api_key_env"`
}

// Request is the /infill request body.
type Request struct {
	IDSlot         int      `json:"id_slot"`
	Model          string   `json:"model,omitempty"`
	InputPrefix    string   `json:"input_prefix"`
	InputSuffix    string   `json:"input_suffix"`
	InputExtra     []Extra  `json:"input_extra"`
	Prompt         string   `json:"prompt"`
	NPredict       int      `json:"n_predict"`
	NIndent        int      `json:"n_indent"`
	TopK           int      `json:"top_k"`
	TopP           float64  `json:"top_p"`
	Temperature    *float64 `json:"temperature,omitempty"`
	Samplers       []string `json:"samplers"`
	Stop           []string `json:"stop,omitempty"`
	Stream         bool     `json:"stream"`
	CachePrompt    bool     `json:"cache_prompt"`
	TMaxPromptMs   int      `json:"t_max_prompt_ms"`
	TMaxPredictMs  int      `json:"t_max_predict_ms"`
	ResponseFields []string `json:"response_fields"`
}

// Result is a finished completion.
type Result struct {
	Content      string
	Endpoint     string
	Duration     time.Duration
	PromptTokens int
	CachedTokens int
}

// response_fields keeps the requested path as the key ("timings/prompt_n").
type response struct {
	Content      string  `json:"content"`
	PromptN      int     `json:"timings/prompt_n"`
	PromptMs     float64 `json:"timings/prompt_ms"`
	PredictedN   int     `json:"timings/predicted_n"`
	PredictedMs  float64 `json:"timings/predicted_ms"`
	TokensCached int     `json:"tokens_cached"`
}

// Client sends /infill requests to the first endpoint that answers. An endpoint that fails
// is skipped for retryAfter, so a dead main server costs one timeout, not one per keystroke.
type Client struct {
	endpoints  []Endpoint
	http       *http.Client
	timeout    time.Duration
	retryAfter time.Duration
	now        func() time.Time

	mu        sync.Mutex
	downUntil map[int]time.Time
}

// NewClient creates a client. timeout bounds one request to one endpoint.
func NewClient(endpoints []Endpoint, timeout time.Duration, retryAfter time.Duration) *Client {
	return &Client{
		endpoints:  endpoints,
		http:       &http.Client{},
		timeout:    timeout,
		retryAfter: retryAfter,
		now:        time.Now,
		downUntil:  map[int]time.Time{},
	}
}

// ErrNoEndpoints means no endpoint is configured.
var ErrNoEndpoints = errors.New("no endpoints configured")

// Infill sends the request to the endpoints in order until one succeeds.
func (client *Client) Infill(ctx context.Context, request Request) (Result, error) {
	if len(client.endpoints) == 0 {
		return Result{}, ErrNoEndpoints
	}
	var failures []string
	for _, index := range client.order() {
		endpoint := client.endpoints[index]
		started := client.now()
		decoded, err := client.post(ctx, endpoint, request)
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if err != nil {
			client.markDown(index)
			failures = append(failures, fmt.Sprintf("%s: %v", endpoint.label(), err))
			continue
		}
		client.markUp(index)
		return Result{
			Content:      decoded.Content,
			Endpoint:     endpoint.label(),
			Duration:     client.now().Sub(started),
			PromptTokens: decoded.PromptN,
			CachedTokens: decoded.TokensCached,
		}, nil
	}
	return Result{}, errors.New(strings.Join(failures, "; "))
}

// order lists endpoint indexes: the ones not marked down first, in configured order, then
// the ones marked down (so with everything down we still try instead of giving up).
func (client *Client) order() []int {
	client.mu.Lock()
	defer client.mu.Unlock()
	now := client.now()
	up := []int{}
	down := []int{}
	for index := range client.endpoints {
		if until, found := client.downUntil[index]; found && now.Before(until) {
			down = append(down, index)
		} else {
			up = append(up, index)
		}
	}
	return append(up, down...)
}

func (client *Client) markDown(index int) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.downUntil[index] = client.now().Add(client.retryAfter)
}

func (client *Client) markUp(index int) {
	client.mu.Lock()
	defer client.mu.Unlock()
	delete(client.downUntil, index)
}

func (client *Client) post(ctx context.Context, endpoint Endpoint, request Request) (response, error) {
	request.Model = endpoint.Model
	body, err := json.Marshal(request)
	if err != nil {
		return response{}, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, client.timeout)
	defer cancel()
	httpRequest, err := http.NewRequestWithContext(requestCtx, http.MethodPost, strings.TrimRight(endpoint.URL, "/")+"/infill", bytes.NewReader(body))
	if err != nil {
		return response{}, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	if endpoint.APIKeyEnv != "" {
		if key := os.Getenv(endpoint.APIKeyEnv); key != "" {
			httpRequest.Header.Set("Authorization", "Bearer "+key)
		}
	}
	httpResponse, err := client.http.Do(httpRequest)
	if err != nil {
		return response{}, err
	}
	defer httpResponse.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(httpResponse.Body, 4<<20))
	if err != nil {
		return response{}, err
	}
	if httpResponse.StatusCode != http.StatusOK {
		return response{}, fmt.Errorf("HTTP %d: %s", httpResponse.StatusCode, strings.TrimSpace(string(payload[:min(len(payload), 200)])))
	}
	var decoded response
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return response{}, fmt.Errorf("decoding response: %w", err)
	}
	return decoded, nil
}

// Warmup sends the extra context with n_predict 0, so llama-server has it in its prompt
// cache before the next completion needs it.
func (client *Client) Warmup(ctx context.Context, extra []Extra) error {
	zero := 0.0
	_, err := client.Infill(ctx, Request{
		InputExtra:     extra,
		NPredict:       0,
		Temperature:    &zero,
		Samplers:       []string{},
		CachePrompt:    true,
		TMaxPromptMs:   1,
		TMaxPredictMs:  1,
		ResponseFields: []string{""},
	})
	return err
}

func (endpoint Endpoint) label() string {
	if endpoint.Name != "" {
		return endpoint.Name
	}
	return endpoint.URL
}
