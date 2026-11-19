<p align="center"><img src="assets/logo.png" width="180" alt="J.AI"></p>

# J.AI

A private desktop chat app for AI models running locally through [Ollama](https://ollama.com). One small `.exe`, no installer, nothing leaves your PC unless a tool (like web search) fetches something for you.

## Features
- Chat UI with history, search, pinning, Markdown, tables, code blocks (copy, download, HTML preview)
- Message queue: keep typing while a reply is generating; queued messages send in order, or use Send now
- Model library: one-click installs grouped by task, live download progress, and a GPU fit check
- Think toggle and response styles (Normal, Concise, Explanatory, Coding, Creative, Precise)
- Built-in tools: web search and page reading, calculator, JavaScript sandbox, memory, Python (asks first)
- MCP servers (stdio) using the standard mcpServers config format, with per-tool approval
- Images and text/code file attachments, voice input, read aloud
- Phone access: pair your phone with a 6-digit code and chat from its browser on your home network; chats sync between devices
- API for other apps: OpenAI-compatible endpoint protected by an API key
- Web request tool: models can call web APIs (asks before every request)
- Studio: image, video and audio generation on your GPU through a local ComfyUI (built-in text-to-image, plus any ComfyUI workflow you add)
- Image generation through Ollama's experimental image models (where Ollama supports it)
- Projects: group chats with their own instructions, knowledge files and code folder
- Code workspace: a coding agent that lists, reads, searches and edits files and runs commands in one folder you choose (asks before changes; reads `AGENTS.md`)
- Sub-agents, plan mode and an after-edit hook for coding work
- Artifacts gallery: every page, image and long code block made in your chats
- Plugins: slash-command skills (built-in and your own) and one-click MCP connectors
- Scheduled tasks: prompts that run on a schedule, with web search, delivered as new chats
- Themes: six color themes, a custom accent color, light mode, and a backdrop image behind the conversation
- Settings: profile and preferences, dark/light/system theme, context length, keep-alive, Ollama speed settings
- Speed: models preload on start and stay loaded, auto context length based on VRAM, thinking off unless asked

## Download
Get the latest `J.AI-Setup.exe` from the [Releases](../../releases/latest) page. Windows may show "Windows protected your PC" because the exe isn't code-signed: click **More info → Run anyway**. `SHA256SUMS.txt` in each release lets you check the download.

## Install
Run `J.AI-Setup.exe`. It installs J.AI for your Windows account (no admin needed), adds shortcuts and an uninstaller, then runs a system check: Ollama (required), Node.js, uv, Python and Git (optional tools), your browser, graphics card and free disk space. It offers to install whatever is missing, starts Ollama, and offers a starter model if none is installed. The same check is in Settings → About.

Or run the portable `J.AI.exe` directly; it needs Ollama installed and running.

Chats, memory, paired devices and MCP config are stored in `%APPDATA%\J.AI`.

## Updates
J.AI checks this repo's latest release when it starts. If a newer version exists it offers **Update now**, downloads `J.AI-Setup.exe`, checks it against `SHA256SUMS.txt`, and installs it. Portable copies get a link to the download page instead.

## Running and removing
- Closing the window keeps J.AI in the system tray. Click the tray icon to reopen; right-click → **Quit** to close it fully.
- Uninstall from the Start menu (**Uninstall J.AI**), Windows Settings → Apps, or Settings → About inside J.AI.
- The installer closes and replaces any older copy.

## Connect your phone
1. On the PC: Settings → Phone & API → turn on **Allow phone access**. If Windows Firewall asks, allow J.AI on **Private networks**.
2. Put the phone on the same Wi-Fi as the PC.
3. Open the address J.AI shows (like `http://192.168.1.20:47812`) in the phone's browser.
4. On the PC click **Pair a device** and type the 6-digit code on the phone.
5. Optional: Add to Home Screen. Away from home, use Tailscale on both devices and the `100.x` address.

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
