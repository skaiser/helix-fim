package fim

import (
	"math/rand"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// Extra is one entry of /infill's input_extra.
type Extra struct {
	Filename string `json:"filename"`
	Text     string `json:"text"`
}

type chunk struct {
	filename string
	lines    []string
}

// Ring is the extra context sent with every request. New chunks wait in a queue and move
// into the ring while the user is idle. Extra context comes first in the prompt, so every
// change to the ring invalidates llama-server's prompt cache: changing it only when idle,
// and warming the cache right after, keeps completions fast.
type Ring struct {
	mu        sync.Mutex
	chunks    []chunk
	queued    []chunk
	maxChunks int
	maxQueued int
	chunkSize int
	random    *rand.Rand
}

// NewRing creates a ring holding up to maxChunks chunks of about chunkSize/2 lines each.
func NewRing(maxChunks int, chunkSize int, random *rand.Rand) *Ring {
	return &Ring{maxChunks: maxChunks, maxQueued: 16, chunkSize: chunkSize, random: random}
}

// Pick queues a chunk taken from lines (a random window of chunkSize/2 lines when lines
// is longer than chunkSize). With evict, similar chunks already queued or in the ring are
// replaced; without it, a similar existing chunk means the new one is dropped.
func (ring *Ring) Pick(filename string, lines []string, evict bool) {
	if ring.maxChunks <= 0 || len(lines) < 3 {
		return
	}
	ring.mu.Lock()
	defer ring.mu.Unlock()

	picked := lines
	if len(lines)+1 >= ring.chunkSize {
		half := ring.chunkSize / 2
		start := ring.random.Intn(max(1, len(lines)-half))
		picked = lines[start:min(start+half, len(lines))]
	}
	picked = slices.Clone(picked)

	for _, existing := range ring.chunks {
		if slices.Equal(existing.lines, picked) {
			return
		}
	}
	for _, existing := range ring.queued {
		if slices.Equal(existing.lines, picked) {
			return
		}
	}

	var dropped bool
	ring.queued, dropped = removeSimilar(ring.queued, picked, 0.9, evict)
	if dropped {
		return
	}
	ring.chunks, dropped = removeSimilar(ring.chunks, picked, 0.9, evict)
	if dropped {
		return
	}

	if len(ring.queued) >= ring.maxQueued {
		ring.queued = ring.queued[1:]
	}
	ring.queued = append(ring.queued, chunk{filename: filename, lines: picked})
}

// removeSimilar removes chunks more similar than threshold to lines. Without evict it
// removes nothing and reports dropped=true when a similar chunk exists.
func removeSimilar(chunks []chunk, lines []string, threshold float64, evict bool) ([]chunk, bool) {
	kept := chunks[:0:0]
	for _, existing := range chunks {
		if Similarity(existing.lines, lines) > threshold {
			if !evict {
				return chunks, true
			}
			continue
		}
		kept = append(kept, existing)
	}
	return kept, false
}

// EvictSimilar removes ring chunks more similar than threshold to lines (the local context:
// a chunk repeating it pushes the model to copy what is already there).
func (ring *Ring) EvictSimilar(lines []string, threshold float64) int {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	before := len(ring.chunks)
	kept := ring.chunks[:0:0]
	for _, existing := range ring.chunks {
		if Similarity(existing.lines, lines) <= threshold {
			kept = append(kept, existing)
		}
	}
	ring.chunks = kept
	return before - len(kept)
}

// Promote moves every queued chunk into the ring (dropping the oldest ones beyond
// maxChunks) and reports whether the ring changed. One batch means one prompt-cache
// rebuild, where llama.vim's one chunk per second rebuilds it once per chunk.
func (ring *Ring) Promote() bool {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	if len(ring.queued) == 0 {
		return false
	}
	ring.chunks = append(ring.chunks, ring.queued...)
	ring.queued = nil
	if overflow := len(ring.chunks) - ring.maxChunks; overflow > 0 {
		ring.chunks = ring.chunks[overflow:]
	}
	return true
}

// Extra returns the ring as input_extra entries, oldest first.
func (ring *Ring) Extra() []Extra {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	extra := make([]Extra, 0, len(ring.chunks))
	for _, existing := range ring.chunks {
		extra = append(extra, Extra{Filename: existing.filename, Text: strings.Join(existing.lines, "\n") + "\n"})
	}
	return extra
}

// Sizes returns the number of chunks in the ring and in the queue.
func (ring *Ring) Sizes() (int, int) {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	return len(ring.chunks), len(ring.queued)
}

// Similarity is llama.vim's chunk similarity: 2 × common words / total words.
func Similarity(first []string, second []string) float64 {
	firstWords := words(first)
	secondWords := words(second)
	if len(firstWords)+len(secondWords) == 0 {
		return 1
	}
	seen := make(map[string]bool, len(firstWords))
	for _, word := range firstWords {
		seen[word] = true
	}
	common := 0
	for _, word := range secondWords {
		if seen[word] {
			common++
		}
	}
	return 2 * float64(common) / float64(len(firstWords)+len(secondWords))
}

func words(lines []string) []string {
	return strings.FieldsFunc(strings.Join(lines, "\n"), func(char rune) bool {
		return !(unicode.IsLetter(char) || unicode.IsDigit(char) || char == '_')
	})
}
