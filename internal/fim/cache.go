package fim

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"unicode/utf8"
)

// Cache keeps recent completions by their local context.
type Cache struct {
	mu       sync.Mutex
	capacity int
	order    *list.List
	entries  map[string]*list.Element
}

type cacheEntry struct {
	key     string
	content string
}

// NewCache creates an LRU cache with the given number of entries.
func NewCache(capacity int) *Cache {
	return &Cache{capacity: capacity, order: list.New(), entries: map[string]*list.Element{}}
}

func cacheKey(prefix string, middle string, suffix string) string {
	sum := sha256.Sum256([]byte(prefix + middle + "\x00" + suffix))
	return hex.EncodeToString(sum[:])
}

// Put stores the completion for this context.
func (cache *Cache) Put(prefix string, middle string, suffix string, content string) {
	if cache.capacity <= 0 {
		return
	}
	key := cacheKey(prefix, middle, suffix)
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if element, found := cache.entries[key]; found {
		element.Value.(*cacheEntry).content = content
		cache.order.MoveToFront(element)
		return
	}
	cache.entries[key] = cache.order.PushFront(&cacheEntry{key: key, content: content})
	for cache.order.Len() > cache.capacity {
		oldest := cache.order.Back()
		cache.order.Remove(oldest)
		delete(cache.entries, oldest.Value.(*cacheEntry).key)
	}
}

// Lookup returns a cached completion for this context. It also finds a completion made a
// few characters earlier on the same line when what was typed since matches its start
// (typing along a suggestion keeps the rest of it), up to maxTyped bytes back.
func (cache *Cache) Lookup(prefix string, middle string, suffix string, maxTyped int) (string, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for typed := 0; typed <= min(len(middle), maxTyped); typed++ {
		cut := len(middle) - typed
		if cut < len(middle) && !utf8.RuneStart(middle[cut]) {
			continue
		}
		element, found := cache.entries[cacheKey(prefix, middle[:cut], suffix)]
		if !found {
			continue
		}
		content := element.Value.(*cacheEntry).content
		alreadyTyped := middle[cut:]
		if !strings.HasPrefix(content, alreadyTyped) {
			continue
		}
		rest := content[len(alreadyTyped):]
		if strings.TrimSpace(rest) == "" {
			continue
		}
		cache.order.MoveToFront(element)
		return rest, true
	}
	return "", false
}
