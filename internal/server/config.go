package server

import (
	"encoding/json"
	"fmt"

	"gitlab.com/theinfinite3/helix-fim/internal/fim"
)

// Config is read from the client's initializationOptions (Helix: the
// [language-server.helix-fim.config] table). Missing keys keep their defaults.
type Config struct {
	Endpoints []fim.Endpoint `json:"endpoints"`

	PrefixLines   int      `json:"n_prefix"`
	SuffixLines   int      `json:"n_suffix"`
	Predict       int      `json:"n_predict"`
	MaxLineSuffix int      `json:"max_line_suffix"`
	Stop          []string `json:"stop"`

	TimeoutMs    int `json:"timeout_ms"`
	RetryAfterMs int `json:"retry_after_ms"`
	MaxPromptMs  int `json:"t_max_prompt_ms"`
	MaxPredictMs int `json:"t_max_predict_ms"`

	RingChunks    int `json:"ring_n_chunks"`
	RingChunkSize int `json:"ring_chunk_size"`
	RingScope     int `json:"ring_scope"`
	RingUpdateMs  int `json:"ring_update_ms"`
	RingIdleMs    int `json:"ring_idle_ms"`

	SameDirFiles    bool `json:"same_dir_files"`
	SameDirMaxFiles int  `json:"same_dir_max_files"`
	MaxFileBytes    int  `json:"max_file_bytes"`

	CacheEntries      int      `json:"cache_entries"`
	TriggerCharacters []string `json:"trigger_characters"`
	Debug             bool     `json:"debug"`
}

// DefaultConfig mirrors llama.vim's defaults where it has one.
func DefaultConfig() Config {
	return Config{
		Endpoints:       []fim.Endpoint{{Name: "local", URL: "http://127.0.0.1:8012"}},
		PrefixLines:     256,
		SuffixLines:     64,
		Predict:         128,
		MaxLineSuffix:   8,
		TimeoutMs:       5000,
		RetryAfterMs:    30000,
		MaxPromptMs:     500,
		MaxPredictMs:    1000,
		RingChunks:      16,
		RingChunkSize:   64,
		RingScope:       1024,
		RingUpdateMs:    1000,
		RingIdleMs:      3000,
		SameDirFiles:    true,
		SameDirMaxFiles: 16,
		MaxFileBytes:    256 * 1024,
		CacheEntries:    250,
	}
}

// ParseConfig applies initializationOptions on top of the defaults.
func ParseConfig(raw json.RawMessage) (Config, error) {
	config := DefaultConfig()
	if len(raw) == 0 || string(raw) == "null" {
		return config, nil
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return DefaultConfig(), fmt.Errorf("initializationOptions: %w", err)
	}
	if len(config.Endpoints) == 0 {
		return config, fmt.Errorf("initializationOptions: endpoints is empty")
	}
	for index, endpoint := range config.Endpoints {
		if endpoint.URL == "" {
			return config, fmt.Errorf("initializationOptions: endpoints[%d] has no url", index)
		}
	}
	return config, nil
}
