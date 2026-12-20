<p align="center"><img src="assets/logo.png" width="180" alt="J.AI"></p>

# J.AI

A private desktop chat app for AI models running locally through [Ollama](https://ollama.com). One small `.exe`, no installer, nothing leaves your PC unless a tool (like web search) fetches something for you.

## Features
- Chat UI with history, search, pinning, Markdown, tables, code blocks (copy, download, HTML preview)
- Message queue: keep typing while a reply is generating; queued messages send in order, or use Send now
- Model library: one-click installs grouped by task, live download progress, and a GPU fit check
- Think toggle and response styles (Normal, Concise, Explanatory, Coding, Creative, Precise)
- Built-in tools: web search and page reading, calculator, JavaScript sandbox, memory, Python (asks first)
- MCP servers using the standard mcpServers config format, with per-tool approval: local (stdio) servers that restart by themselves if they crash, and remote servers by URL (`{"url": "https://…", "headers": {"Authorization": "Bearer …"}}`)
- Images and text/code file attachments, voice input, read aloud
- Phone access: pair your phone with a 6-digit code and chat from its browser on your home network; chats sync between devices
- API for other apps: OpenAI-compatible endpoint protected by an API key
- Web request tool: models can call web APIs (asks before every request)
- Studio: image and video generation on your GPU through a local ComfyUI running in the background. Built-in Z-Image Turbo (text to image), Wan 2.2 (image to video) and SD/SDXL checkpoints, one-click model packs downloaded from the official Hugging Face files (resumable), plus any ComfyUI workflow you add. Chat and Studio hand the GPU to each other automatically
- Models: search and sort the catalog; models installed outside the app show up by themselves
- File uploads: attach images, PDF (scanned PDFs become page images), Word, Excel, PowerPoint, OpenDocument, EPUB, RTF, zip archives, code and text. Long files are cut to the parts that match your question so they fit the model's memory
- Long chats: context grows with the conversation up to what the GPU can hold, then old tool output and the oldest turns are trimmed in a cache-friendly way
- Clean removal: Settings → About lists ComfyUI, its model packs and the tools installed alongside J.AI, each with its own uninstall button; the uninstaller offers the same
- Memory and recall: learns lasting facts (including what each of your projects is), lets you edit them, and recalls matching passages from earlier chats so a name you explained once is understood later. The model can also search your chats and forget outdated facts
- Safe coding edits: every file the agent writes or edits is backed up first, shown as a coloured diff in the chat, and can be undone with one click
- Branches: editing a message or retrying a reply keeps the earlier version; arrows on the message switch between versions
- Browser: models can open pages in a separate private browser (no saved sign-ins), click, fill in forms and move between pages, with a live view of the page in a panel on the right. It cannot open pages on the PC itself and asks before typing
- More tools: find files by pattern, several edits in one step, delete and move files (undoable), read Word/Excel/PowerPoint files and images from the workspace, background commands for dev servers, open a page or file on the PC, weather, the time, a plan checklist the model keeps up to date, questions with answer buttons, and scheduling tasks from chat
- Top bar and activity: back/forward between chats and pages, a chat menu on the title (rename, pin, export, delete), a browser-view button, and an Activity panel listing what the chat produced (pages, code, media, file changes) and used (tools, attachments, recalled chats, background commands)
- Artifacts page: quick starts for a web page, document, chart, diagram, game or image; filter, search, sort, and grid or list view
- PC control (off by default, Windows): with your approval for each action, models can take a screenshot, click, type and press keys in any app, read and write files anywhere (with undo), run commands in any folder, use the clipboard and send email from your account. Files holding sign-ins or keys stay off limits, and none of it works from a phone
- Live browser panel: the AI's browser (Chrome, or Edge when Chrome is missing) fills the side panel, with an address bar, back/forward/reload, and your own clicks, scrolling, typing and paste passed through to the page
- Steps: every reply shows what the AI did, in order and with timings: loading the model, reading the conversation, recalled chats, thinking, each search, page, file and command (open one for its input and result), what sub-agents did, and retries. Live while it works, then folded into one line; Settings → Appearance can keep them open
- Stop really stops: a running command or Python script is ended on the PC, along with anything it started
- Faster lookups: searches, page reads and file reads a model asks for together run side by side
- Work line: while a reply is running, a line above the chat box says what the AI is doing and for how long, and expands to the steps so far
- Ctrl+Enter sends immediately, interrupting a running reply
- Plans that keep moving: when a model announces its next step and stops, J.AI nudges it to carry on; an unfinished plan shows as paused with Continue and Dismiss
- Memory that keeps up: after each exchange J.AI learns from both sides of the conversation, corrects outdated facts and keeps a short summary of each chat for recall
- Documents panel: scripts, files, documents and notes in a reply appear as a card and open beside the chat, filling in live as they are written, with line numbers, syntax colours, Preview/Source for Markdown and HTML, Copy and Download with the right file name
- Data tools: regex search with context, file diff, JSON and CSV queries, SQLite queries, text and image conversion, encoding and hashing, Wikipedia lookup, system facts, file download
- Working habits: timers that fire a prompt in the chat, skills the model saves after a task and reuses, a self-review step, and per-step plan updates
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
Every time J.AI opens it checks this repo's latest release first. If a newer version exists it downloads `J.AI-Setup.exe`, checks it against `SHA256SUMS.txt`, installs it and reopens, so you always start on the newest version (the window shows "Updating J.AI" meanwhile). A copy left running in the tray updates itself the same way when nobody is using it. Turn this off in Settings → About → Update automatically. A release that fails to install is not retried in a loop, and J.AI opens the current version instead.

While the repository is private, GitHub only shows its releases to signed-in users: paste a fine-grained token with read-only access to the repository's Contents into Settings → About → GitHub token (it is kept in `%APPDATA%\J.AI\update.json` inside your Windows user folder and is only sent to GitHub). Portable copies get a link to the download page instead.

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
- Web tools (search, page reading, web requests, downloads) can't connect to the PC itself, even through a hostname or redirect that points back to it.
- Chats are saved in `state.json` with a daily backup (`state.json.bak`). If the file is ever damaged, J.AI keeps it aside and restores the backup instead of starting empty.

## Build
Requires Go 1.24+.

```powershell
.\build.ps1
```

This writes `dist\J.AI.exe` and `dist\J.AI-Setup.exe`.

The icon is embedded from `rsrc_windows_amd64.syso`. To regenerate it from PNGs, see `tools/icongen`.

## How it works
`J.AI.exe` serves the UI (`index.html`, embedded) on `127.0.0.1:47811`, relays a small allowlist of Ollama API calls (so no CORS setup is needed), runs built-in tools and MCP servers, and shows the UI in its own native window through WebView2, the web engine built into Windows 10 and 11 (if WebView2 is missing it falls back to an Edge or Chrome app window). Links to other websites open in your default browser. Requests from other websites are rejected.

PDF reading uses [PDF.js](https://mozilla.github.io/pdf.js/) (Apache 2.0), bundled in `assets/lib`.
