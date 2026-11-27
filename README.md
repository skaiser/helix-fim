# helix-fim

Note: This repo is a mirror of https://gitlab.com/theinfinite3/helix-fim

A small language server that gives [Helix](https://helix-editor.com) local code completions from
[llama.cpp](https://github.com/ggml-org/llama.cpp)'s `llama-server` (directly or behind
[llama-swap](https://github.com/mostlygeek/llama-swap)), using its fill-in-the-middle endpoint `/infill`.

- **One static binary, standard library only.** Builds anywhere Go does, including OpenBSD.
- **Real FIM with project context.** It sends the code before and after the cursor plus a rolling set of snippets
  from your other files (`input_extra`), the approach of ggml-org's
  [llama.vim](https://github.com/ggml-org/llama.vim). In a Go package the sibling files define the types you use,
  so those are included automatically.
- **Fast.** Cached completions (also while you keep typing along a suggestion), a newer request cancels the
  older one, and the extra context only changes while you're idle so llama-server's prompt cache keeps hitting.
- **Fallback endpoints.** List several servers; one that fails is skipped for 30 s and the next one answers.

Helix has no ghost text yet (inline completion is an open draft PR, helix-editor/helix#14876), so a suggestion
appears as **one entry in the normal completion menu**, next to gopls' entries.

## Install

Needs Go ≥ 1.22 (OpenBSD: `doas pkg_add go git`).

```sh
git clone https://gitlab.com/theinfinite3/helix-fim.git
cd helix-fim
go build -trimpath -ldflags "-s -w -X gitlab.com/theinfinite3/helix-fim/internal/server.Version=$(git describe --always --dirty)" -o ~/bin/helix-fim .
helix-fim -version
```

`~/bin` must be on the `PATH` Helix sees (or use the full path as `command` below).

## Server side

Any `llama-server` serving a FIM-capable model (Qwen2.5-Coder, Qwen3-Coder, Codestral, …). Check it once:

```sh
curl -s http://primary-host:8000/infill -H 'Content-Type: application/json' \
  -d '{"model":"p40/fim","input_prefix":"package main\n\nfunc main() {\n","input_suffix":"\n}\n","prompt":"\tx := ","n_predict":16}'
```

A JSON reply with `"content"` holding code means it works. `--cache-reuse 256` on the llama-server command line
helps the prompt cache.

## Helix configuration

`~/.config/helix/languages.toml`:

```toml
[language-server.helix-fim]
command = "helix-fim"
# args = ["-log", "/tmp/helix-fim.log"]   # optional: log to a file instead of Helix's log

[language-server.helix-fim.config]
endpoints = [
  { name = "primary", url = "http://primary-host:8000", model = "fim" },
  { name = "fallback", url = "http://fallback-host:8000", model = "fim" },
]

[[language]]
name = "go"
language-servers = ["gopls", "golangci-lint-lsp", "helix-fim"]
```

Setting `language-servers` replaces Helix's default list for that language, so list the defaults too
(`hx --health go` shows them). Add `"helix-fim"` to every language you want completions in.

Check with `hx --health go`: `helix-fim` should show as found.

### Options (`[language-server.helix-fim.config]`)

| Key | Default | What it does |
| --- | --- | --- |
| `endpoints` | `[{ name = "local", url = "http://127.0.0.1:8012" }]` | Servers in order of preference. `url` is the base URL (`/infill` is appended), `model` is sent as `model` (llama-swap routes on it), `api_key_env` names an environment variable whose value is sent as `Authorization: Bearer …` |
| `n_prefix` | 256 | Lines above the cursor |
| `n_suffix` | 64 | Lines below the cursor |
| `n_predict` | 128 | Max tokens per completion |
| `max_line_suffix` | 8 | Automatic completion is skipped when more than this many characters follow the cursor on its line (`Ctrl-x` still asks) |
| `stop` | `[]` | Stop strings |
| `timeout_ms` | 5000 | Per request and endpoint, then the next endpoint is tried |
| `retry_after_ms` | 30000 | How long a failed endpoint is skipped |
| `t_max_prompt_ms`, `t_max_predict_ms` | 500, 1000 | llama-server time limits for FIM |
| `ring_n_chunks` | 16 | Snippets of extra context kept (0 turns extra context off) |
| `ring_chunk_size` | 64 | Lines per snippet window (a snippet is half of it) |
| `ring_scope` | 1024 | How far above the cursor the same file is sampled |
| `ring_update_ms`, `ring_idle_ms` | 1000, 3000 | New snippets are added when nothing was typed for `ring_idle_ms` (checked every `ring_update_ms`, 0 = never) |
| `same_dir_files` | true | Use files with the same extension in the same directory as context |
| `same_dir_max_files` | 16 | Most recently modified first |
| `max_file_bytes` | 262144 | Bigger sibling files are skipped |
| `cache_entries` | 250 | Completions cached |
| `trigger_characters` | `[]` | Extra characters that open the menu (Helix already asks after 2 word characters) |
| `debug` | false | Log every completion: endpoint, time, extra snippets, prompt tokens |

## Using it

- Type and pause. The menu shows the suggestion (detail column: `helix-fim · rtx · 312ms`, or `· cache`). The
  label is its first line, with `⏎…` when there's more; the documentation popup shows all of it. `Tab`/`Enter`
  accepts.
- `Ctrl-x` in insert mode asks right there, also mid-line.
- On an empty or whitespace-only line, the suggestion replaces the line's whitespace with its own indentation.
- Extra context: snippets from files you open, save or close, from far away in the current file, and from sibling
  files. They're added only while you're idle, and llama-server gets a warm-up request right after, so the next
  completion doesn't pay for reading them.

## Troubleshooting

- `:log-open` in Helix shows what Helix logged from the server's stderr (`helix-fim: …`). If you don't see those
  lines, use `args = ["-log", "/tmp/helix-fim.log"]` and read that file. The first line lists the endpoints it read.
- Set `debug = true` to see each completion's endpoint, time and prompt size.
- Nothing appears: check the curl above from the same machine (firewalls), and that the language is listed with
  `helix-fim` in `languages.toml`.

## How it works

| File | Role |
| --- | --- |
| `internal/rpc` | LSP framing (Content-Length + JSON-RPC 2.0) over stdin/stdout |
| `internal/textdoc` | Open documents, position encodings (UTF-8 preferred, UTF-16/32 supported), edits |
| `internal/fim/context.go` | Splits the text around the cursor into `input_prefix` / `prompt` / `input_suffix` |
| `internal/fim/ring.go` | The extra-context ring buffer with llama.vim's similarity-based dedupe |
| `internal/fim/cache.go` | LRU cache, including "typed along the suggestion" hits |
| `internal/fim/client.go` | `/infill` client, endpoint fallback, warm-up requests |
| `internal/fim/clean.go` | Trims completions that repeat code already after the cursor |
| `internal/server` | The language server: lifecycle, documents, completion, cancellation |

## Development

```sh
go vet ./...
go test -race ./...
GOOS=openbsd GOARCH=amd64 go build -o /dev/null .   # cross-compile check
```

## License

Apache-2.0 — see `LICENSE`.
