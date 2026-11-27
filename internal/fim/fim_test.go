package fim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var goFile = []string{
	"package main",
	"",
	"func add(first int, second int) int {",
	"\treturn fir",
	"}",
	"",
	"func main() {}",
}

func TestBuildLocalSplitsAroundTheCursor(t *testing.T) {
	local := BuildLocal(goFile, 3, len("\treturn fir"), 256, 64)
	if local.Prefix != "package main\n\nfunc add(first int, second int) int {\n" {
		t.Errorf("prefix = %q", local.Prefix)
	}
	if local.Middle != "\treturn fir" {
		t.Errorf("middle = %q", local.Middle)
	}
	if local.Suffix != "\n}\n\nfunc main() {}\n" {
		t.Errorf("suffix = %q", local.Suffix)
	}
	if local.Indent != 1 || local.BlankLine {
		t.Errorf("indent = %d, blank = %v", local.Indent, local.BlankLine)
	}
}

func TestBuildLocalLimitsLines(t *testing.T) {
	local := BuildLocal(goFile, 3, 0, 1, 1)
	if local.Prefix != "func add(first int, second int) int {\n" || local.Suffix != "\treturn fir\n}\n" {
		t.Fatalf("prefix %q suffix %q", local.Prefix, local.Suffix)
	}
}

func TestBuildLocalBlankLine(t *testing.T) {
	lines := []string{"func f() {", "\t\t", "}"}
	local := BuildLocal(lines, 1, 2, 256, 64)
	if !local.BlankLine || local.Middle != "" || local.Indent != 0 {
		t.Fatalf("blank line context = %+v", local)
	}
}

func TestRingQueuesPromotesAndDedupes(t *testing.T) {
	ring := NewRing(2, 64, rand.New(rand.NewSource(1)))
	ring.Pick("a.go", []string{"alpha one", "alpha two", "alpha three"}, true)
	ring.Pick("a.go", []string{"alpha one", "alpha two", "alpha three"}, true)
	ring.Pick("b.go", []string{"beta one", "beta two", "beta three"}, true)
	ring.Pick("c.go", []string{"gamma one", "gamma two", "gamma three"}, true)
	if chunks, queued := ring.Sizes(); chunks != 0 || queued != 3 {
		t.Fatalf("sizes = %d, %d (duplicate must be dropped)", chunks, queued)
	}
	for ring.Promote() {
	}
	extra := ring.Extra()
	if len(extra) != 2 || extra[0].Filename != "b.go" || extra[1].Filename != "c.go" {
		t.Fatalf("ring keeps the newest 2 in order, got %+v", extra)
	}
	if extra[0].Text != "beta one\nbeta two\nbeta three\n" {
		t.Fatalf("chunk text = %q", extra[0].Text)
	}
}

func TestRingSkipsTinyChunksAndWindowsLongOnes(t *testing.T) {
	ring := NewRing(4, 8, rand.New(rand.NewSource(1)))
	ring.Pick("tiny.go", []string{"x", "y"}, true)
	long := make([]string, 100)
	for index := range long {
		long[index] = fmt.Sprintf("line %d", index)
	}
	ring.Pick("long.go", long, true)
	ring.Promote()
	extra := ring.Extra()
	if len(extra) != 1 || extra[0].Filename != "long.go" {
		t.Fatalf("extra = %+v", extra)
	}
	if lines := strings.Count(extra[0].Text, "\n"); lines != 4 {
		t.Fatalf("a long file contributes chunkSize/2 lines, got %d", lines)
	}
}

func TestRingSimilarChunks(t *testing.T) {
	ring := NewRing(4, 64, rand.New(rand.NewSource(1)))
	base := []string{"func handler(writer http.ResponseWriter, request *http.Request) {", "\twriter.WriteHeader(200)", "}"}
	ring.Pick("a.go", base, true)
	similar := []string{"func handler(writer http.ResponseWriter, request *http.Request) {", "\twriter.WriteHeader(204)", "}"}
	ring.Pick("b.go", similar, false)
	if _, queued := ring.Sizes(); queued != 1 {
		t.Fatalf("without evict a similar chunk is dropped, queued = %d", queued)
	}
	ring.Pick("b.go", similar, true)
	ring.Promote()
	if extra := ring.Extra(); len(extra) != 1 || extra[0].Filename != "b.go" {
		t.Fatalf("with evict the new chunk replaces the old one, got %+v", extra)
	}
	if removed := ring.EvictSimilar(base, 0.5); removed != 1 {
		t.Fatalf("EvictSimilar removed %d", removed)
	}
}

func TestSimilarity(t *testing.T) {
	if value := Similarity([]string{"a b c"}, []string{"a b c"}); value != 1 {
		t.Fatalf("identical = %v", value)
	}
	if value := Similarity([]string{"a b"}, []string{"c d"}); value != 0 {
		t.Fatalf("disjoint = %v", value)
	}
}

func TestCacheExactAndTypedAlong(t *testing.T) {
	cache := NewCache(8)
	cache.Put("prefix\n", "\treturn fir", "\n}\n", "st + second")
	if content, found := cache.Lookup("prefix\n", "\treturn fir", "\n}\n", 128); !found || content != "st + second" {
		t.Fatalf("exact = %q, %v", content, found)
	}
	if content, found := cache.Lookup("prefix\n", "\treturn first +", "\n}\n", 128); !found || content != " second" {
		t.Fatalf("typed along = %q, %v", content, found)
	}
	if _, found := cache.Lookup("prefix\n", "\treturn firx", "\n}\n", 128); found {
		t.Fatal("typed text that diverges from the completion must miss")
	}
	if _, found := cache.Lookup("prefix\n", "\treturn first + second", "\n}\n", 128); found {
		t.Fatal("a fully typed completion has nothing left to offer")
	}
}

func TestCacheEvictsOldest(t *testing.T) {
	cache := NewCache(2)
	cache.Put("", "a", "", "1")
	cache.Put("", "b", "", "2")
	cache.Put("", "c", "", "3")
	if _, found := cache.Lookup("", "a", "", 0); found {
		t.Fatal("oldest entry should be evicted")
	}
	if content, found := cache.Lookup("", "c", "", 0); !found || content != "3" {
		t.Fatalf("newest = %q", content)
	}
}

func TestCleanTrimsRepeatsAndExistingText(t *testing.T) {
	local := BuildLocal([]string{"func f() {", "\tx := compute(", "}"}, 1, len("\tx := compute("), 256, 64)
	local.LineCurSuffix = ")"
	if got := Clean("value)", local); got != "value" {
		t.Errorf("text already after the cursor: %q", got)
	}

	block := BuildLocal([]string{"func f() {", "\t", "}", "", "func g() {}"}, 1, 1, 256, 64)
	if got := Clean("\treturn 1\n}\n", block); got != "\treturn 1" {
		t.Errorf("trailing repeat of the closing brace: %q", got)
	}
	if got := Clean("  \n\n", block); got != "" {
		t.Errorf("whitespace-only: %q", got)
	}
}

type recordedRequest struct {
	Path          string
	Authorization string
	Body          Request
}

type fakeServer struct {
	mu       sync.Mutex
	requests []recordedRequest
	status   int
	content  string
	delay    time.Duration
}

func (fake *fakeServer) handler() http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var body Request
		_ = json.NewDecoder(request.Body).Decode(&body)
		fake.mu.Lock()
		fake.requests = append(fake.requests, recordedRequest{Path: request.URL.Path, Authorization: request.Header.Get("Authorization"), Body: body})
		status, content, delay := fake.status, fake.content, fake.delay
		fake.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if status != 0 && status != http.StatusOK {
			http.Error(writer, "boom", status)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"content": content, "timings/prompt_n": 12, "tokens_cached": 40})
	}
}

func (fake *fakeServer) count() int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return len(fake.requests)
}

func TestClientFallsBackAndRemembersDownEndpoints(t *testing.T) {
	broken := &fakeServer{status: http.StatusBadGateway}
	brokenServer := httptest.NewServer(broken.handler())
	defer brokenServer.Close()
	backup := &fakeServer{content: "completion"}
	backupServer := httptest.NewServer(backup.handler())
	defer backupServer.Close()

	t.Setenv("FIM_TEST_KEY", "secret")
	client := NewClient([]Endpoint{
		{Name: "rtx", URL: brokenServer.URL, Model: "fim"},
		{Name: "p40", URL: backupServer.URL + "/", Model: "p40/fim", APIKeyEnv: "FIM_TEST_KEY"},
	}, time.Second, time.Minute)

	result, err := client.Infill(context.Background(), Request{InputPrefix: "a", Prompt: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "completion" || result.Endpoint != "p40" || result.PromptTokens != 12 || result.CachedTokens != 40 {
		t.Fatalf("result = %+v", result)
	}
	recorded := backup.requests[0]
	if recorded.Path != "/infill" || recorded.Body.Model != "p40/fim" || recorded.Authorization != "Bearer secret" {
		t.Fatalf("backup request = %+v", recorded)
	}
	if broken.requests[0].Body.Model != "fim" {
		t.Fatalf("each endpoint gets its own model, got %q", broken.requests[0].Body.Model)
	}

	if _, err := client.Infill(context.Background(), Request{}); err != nil {
		t.Fatal(err)
	}
	if broken.count() != 1 {
		t.Fatalf("a failed endpoint is skipped until retryAfter, but it got %d requests", broken.count())
	}
}

func TestClientTimeoutMovesOn(t *testing.T) {
	slow := &fakeServer{content: "late", delay: 300 * time.Millisecond}
	slowServer := httptest.NewServer(slow.handler())
	defer slowServer.Close()
	fast := &fakeServer{content: "fast"}
	fastServer := httptest.NewServer(fast.handler())
	defer fastServer.Close()

	client := NewClient([]Endpoint{{Name: "slow", URL: slowServer.URL}, {Name: "fast", URL: fastServer.URL}}, 50*time.Millisecond, time.Minute)
	result, err := client.Infill(context.Background(), Request{})
	if err != nil || result.Endpoint != "fast" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

func TestClientStopsWhenTheCallerCancels(t *testing.T) {
	slow := &fakeServer{content: "late", delay: 200 * time.Millisecond}
	slowServer := httptest.NewServer(slow.handler())
	defer slowServer.Close()
	client := NewClient([]Endpoint{{URL: slowServer.URL}}, time.Second, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	if _, err := client.Infill(ctx, Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := client.Infill(context.Background(), Request{}); err != nil {
		t.Fatalf("a cancelled request must not mark the endpoint down: %v", err)
	}
}

func TestWarmupSendsOnlyExtraContext(t *testing.T) {
	fake := &fakeServer{}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	client := NewClient([]Endpoint{{URL: server.URL, Model: "fim"}}, time.Second, time.Minute)
	if err := client.Warmup(context.Background(), []Extra{{Filename: "a.go", Text: "x\n"}}); err != nil {
		t.Fatal(err)
	}
	body := fake.requests[0].Body
	if body.NPredict != 0 || len(body.InputExtra) != 1 || body.InputPrefix != "" || !body.CachePrompt {
		t.Fatalf("warmup body = %+v", body)
	}
}
