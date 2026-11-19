<p align="center"><img src="assets/logo.png" width="180" alt="J.AI"></p>

# J.AI

A private, Claude-style desktop chat app for AI models running locally through [Ollama](https://ollama.com). One small `.exe`, no installer, nothing leaves your PC unless a tool (like web search) fetches something for you.

## Features
- Chat UI with history, search, pinning, Markdown, tables, code blocks (copy, download, HTML preview)
- Model library: one-click installs grouped by task, live download progress, and a GPU fit check
- Think toggle and response styles (Normal, Concise, Explanatory, Coding, Creative, Precise)
- Built-in tools: web search and page reading, calculator, JavaScript sandbox, memory, Python (asks first)
- MCP servers (stdio) using the Claude Desktop config format, with per-tool approval
- Images and text/code file attachments, voice input, read aloud
- Phone access: pair your phone with a 6-digit code and chat from its browser on your home network; chats sync between devices
- API for other apps: OpenAI-compatible endpoint protected by an API key
- Web request tool: models can call web APIs (asks before every request)
- Settings: profile and preferences, dark/light/system theme, context length, keep-alive, Ollama speed settings
- Speed: models preload on start and stay loaded, auto context length based on VRAM, thinking off unless asked

## Install
Run `J.AI-Setup.exe`. It installs J.AI for your Windows account (no admin needed), adds shortcuts and an uninstaller, and offers to install Ollama (required) plus Node.js and Python (optional, for MCP servers and the Python tool).

Or run the portable `J.AI.exe` directly; it needs Ollama installed and running.

Chats, memory, paired devices and MCP config are stored in `%APPDATA%\J.AI`.

## Security
- The PC window is served on `127.0.0.1:47811` only, and rejects requests from other websites.
- Phone & API access is off by default. When on, it listens on port `47812`, accepts private-network addresses only, and requires a paired device (one-time code, then a random token stored as a hash) or the API key.
- Paired devices can't change PC settings, delete models, or run Python, web requests or MCP tools unless you allow it.
- There is no TLS, so only use it on networks you trust (home Wi-Fi or Tailscale). Don't port-forward it to the internet.

## Build
Requires Go 1.24+.

```powershell
.\build.ps1
```

This writes `dist\J.AI.exe` and `dist\J.AI-Setup.exe`.

The icon is embedded from `rsrc_windows_amd64.syso`. To regenerate it from PNGs, see `tools/icongen`.

## How it works
`J.AI.exe` serves the UI (`index.html`, embedded) on `127.0.0.1:47811`, relays a small allowlist of Ollama API calls (so no CORS setup is needed), runs built-in tools and MCP servers, and opens the UI in an app window. Requests from other websites are rejected.
