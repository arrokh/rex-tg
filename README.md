# rex-tg

**Keep working with the coding agents on your Mac from Telegram.**

Say Codex is running tests in Rex when you leave your desk. Open its Telegram topic to check the result, ask for a fix, or answer a supported permission prompt. The same session stays on your Mac with its workspace and permissions.

[Quick start](#quick-start) · [Feature preview](#feature-preview) · [Daily use](docs/quickstart.md#daily-use) · [Troubleshooting](docs/reference.md#troubleshooting) · [All docs](docs/README.md)

## Quick start

**You need:** macOS, [Rex Beta](https://www.superlogical.com/rex/docs/installation), Homebrew, and one agent already signed in and working in a Rex pane: pi, Claude Code (or CUX), or Codex.

1. **Install the CLI on your Mac.**

   ```sh
   brew tap arrokh/rex-tg https://github.com/arrokh/rex-tg
   brew install arrokh/rex-tg/rex-tg
   ```

2. **Create your bot.** In Telegram, open [@BotFather](https://t.me/BotFather), run `/newbot`, and enable **Bot Settings → Threaded Mode** for the new bot.
3. **Start the bridge and pair.** On your Mac, run `rex-tg login` and paste the bot token only into its local prompt. Run `rex-tg install` to add the agent integrations and start the background service. Send `/start <code>` to **your new bot**, using the one-time code printed by `login`. Then run `rex-tg doctor` on your Mac.
4. **Send your first prompt.** Start a fresh agent in a scratch folder in Rex. For Codex, review and trust the new rex-tg hooks when prompted. Send `/agents` to your bot, open the agent's topic, and send `Reply with: rex-tg is connected. Do not run tools.` The answer should appear in that topic.

[Full setup walkthrough](docs/quickstart.md) · [Build from source](docs/reference.md#build-from-source) · [Homebrew trust and upgrades](docs/reference.md#install-with-homebrew)

Core chat serves one owner in a private bot chat. It needs no webhook, public inbound port, or Tailscale. Bot chats are **not end-to-end encrypted**, and the paired account can send input to your terminals. See the [security policy](SECURITY.md) before linking a sensitive project.

## Feature preview

Use `rex-tg open` on your Mac to open the loopback-only Agent Board in your browser. It groups linked sessions by Rex status, opens Annotate for an exact session, and can send a prompt through the same page-bound safety checks. The optional [Mini App](docs/reference.md#mini-app) remains available on your phone through Telegram and Tailscale. In the Mini App, you can also inspect the Rex pane, browse files, review Git diffs, and annotate replies. This 23-second loop uses sample data.

![The rex-tg Mini App showing agent status, agent and folder selection, a terminal screen, a source file, a Git diff, and an annotated reply](docs/media/rex-tg-features.gif)

Run `rex-tg dashboard` on the Mac, or send `/dashboard` in Telegram with the Mini App enabled, to see [local traffic and delivery metrics](docs/reference.md#dashboard). Opening the dashboard does not poll Telegram.

## Where to go next

| I want to… | Go to |
| --- | --- |
| Follow progress, inspect a pane, or start another agent | [Daily controls](docs/quickstart.md#daily-use) · [All commands](docs/architecture.md#telegram-commands) |
| Browse files and Git changes, or annotate answers on my phone | [Optional Mini App](docs/reference.md#mini-app) |
| Send voice notes | [Hex speech-to-text setup](docs/reference.md#voice-notes) |
| Configure, update, or remove the bridge | [User reference](docs/reference.md) |
| Annotate an agent reply without leaving Rex | [Rex Annotation](https://github.com/arrokh/rex-annotation), a separate macOS plugin; not required by rex-tg |

[Report a bug or request a feature](https://github.com/arrokh/rex-tg/issues/new/choose) · [Contribute](CONTRIBUTING.md) · [Security](SECURITY.md) · [Releases](https://github.com/arrokh/rex-tg/releases) · [MIT license](LICENSE)
