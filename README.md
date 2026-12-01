# Herdr Telegram Bridge

Chat with Pi in [Herdr Core](https://github.com/herdrdev/herdr-core) from Telegram.
The Go bridge uses outbound HTTPS long polling: no Tailscale, webhook, public
port, or direct connection from your phone to your host.

## Quick start

You need Go 1.22+, a macOS or Linux host with Herdr Core (`hc`), a configured Pi
installation, and a dedicated Telegram bot from [@BotFather](https://t.me/BotFather).
[Herdr.app](https://github.com/herdrdev/herdr-app) is optional for viewing sessions.
The standalone `herdr` TUI CLI is not required.

1. Install the included Pi extension:

   ```sh
   mkdir -p ~/.pi/agent/extensions
   cp pi-control.mjs ~/.pi/agent/extensions/herdr-telegram-control.js
   ```

   New Pi sessions load it automatically. For an existing Pi session, type
   `/reload` in Pi itself, not in Telegram.

2. Create a private configuration file:

   ```sh
   (umask 077; cp -n .env.example .env)
   ```

   Set `TELEGRAM_BOT_TOKEN`, `TELEGRAM_ALLOWED_USER_ID` (your own numeric
   Telegram user ID, not the bot ID), and `PI_WORKDIR` (an existing absolute
   project path). Don't commit `.env`.

3. Start the bridge:

   ```sh
   go run .
   ```

4. Open the bot's private chat, tap **Start**, and send a prompt. The first
   prompt starts a dedicated Pi terminal; later messages reuse it. Telegram
   shows **typing…** while the bridge waits for the reply. Send `/show` for
   the command that opens the live session in Herdr.app.

If the terminal exits, the next prompt starts a fresh session. Use `/resume`
to recover a saved conversation. Closing the Herdr.app window alone doesn't
end a terminal that Herdr Core is still running.

## Telegram commands

| Command | Action |
| --- | --- |
| `/start`, `/status` | Show help or check the running session. |
| `/show` | Get the command to open the live session in Herdr.app. |
| `/new`, `/reset` | Start a fresh Pi session without deleting history. |
| `/resume` | List recent saved sessions for the current project. |
| `/resume <session ID>` | Switch to a listed session. |
| `/model`, `/model list` | Show the current model or list available models. |
| `/model <provider/model-id>` | Set the model for the current session. |
| `/usage` | Show estimated token usage and cost for the active session branch. |

`/status` and `/show` don't start a terminal. The Pi extension provides
structured replies and Pi commands; it does not connect to Telegram or need
your bot token.

## Optional configuration

- `HC_BIN` and `PI_BIN`: Set absolute executable paths if the default commands
  aren't on your host's PATH.
- **Manual mode:** Leave `PI_WORKDIR` unset and set `HC_TERMINAL` to a local
  agent from `hc ls`. With Pi and the extension installed, set `PI_COMMANDS=1`
  for structured replies and session commands.
- **Manual fallback:** Without the extension, the bridge sends terminal
  excerpts when it can isolate new output. In a Pi terminal you can instead
  set `PI_SESSION_FILE` to the active session's absolute JSONL path; you must
  update it if the session changes. The extension ignores this option.
- The executable reads `.env` by default. Exported variables override it.
  Use `-config /path/to/config` for a different file or `-config ''` for
  environment variables only.

## Security and limits

- Run one bridge per dedicated bot. Only the configured Telegram user can
  send prompts, and only in a private chat. The bridge accepts one line of
  text per prompt and processes one request at a time.
- Prompts go to an agent with the permissions you've configured in Pi. The
  bridge never auto-approves permission prompts. Use a project and an agent
  configuration you trust, and remember that replies pass through Telegram.
- Keep the host online and the bridge running. This is a standalone bridge,
  not a Herdr.app mod. Messages older than five minutes are ignored.
- The bridge saves the Telegram offset before submitting a prompt. This
  prevents replay on a normal restart, but an interrupted request may be lost.
  If a crash leaves a `.lock` under `.bridge-state/`, verify that the PID
  isn't running the bridge before deleting only the lock file.

## Build and test

```sh
go build -o herdr-telegram-bridge .
go test -race ./...
go vet ./...
```

Tests use mocked Telegram and Herdr Core. Keep `.env` and `.bridge-state/`
out of Git; `.env.example` is the public configuration template.
