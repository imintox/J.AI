# J.AI

A private, Claude-style desktop chat app for AI models running locally through [Ollama](https://ollama.com). One small `.exe`, no installer, nothing leaves your PC unless a tool (like web search) fetches something for you.

## Features
- Chat UI with history, search, pinning, Markdown, tables, code blocks (copy, download, HTML preview)
- Model library: one-click installs grouped by task, live download progress, and a GPU fit check
- Think toggle and response styles (Normal, Concise, Explanatory, Coding, Creative, Precise)
- Built-in tools: web search and page reading, calculator, JavaScript sandbox, memory, Python (asks first)
- MCP servers (stdio) using the Claude Desktop config format, with per-tool approval
- Images and text/code file attachments, voice input, read aloud
- Settings: profile and preferences, dark/light/system theme, context length, keep-alive, Ollama speed settings
- Speed: models preload on start and stay loaded, auto context length based on VRAM, thinking off unless asked

## Run
1. Install and start Ollama.
2. Run `J.AI.exe`. It opens in its own app window (Edge or Chrome).

Chats are stored in `%LOCALAPPDATA%\J.AI`. MCP config lives in `%APPDATA%\J.AI\mcp.json`.

## Build
Requires Go 1.24+.

```powershell
$env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags "-H windowsgui -s -w" -o J.AI.exe .
```

The icon is embedded from `rsrc_windows_amd64.syso`. To regenerate it from PNGs, see `tools/icongen`.

## How it works
`J.AI.exe` serves the UI (`index.html`, embedded) on `127.0.0.1:47811`, relays a small allowlist of Ollama API calls (so no CORS setup is needed), runs built-in tools and MCP servers, and opens the UI in an app window. Requests from other websites are rejected.
