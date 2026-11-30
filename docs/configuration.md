# Configuration

> Moved from `AGENTS.md` to keep the always-on project rules under the context injection limit. `AGENTS.md` links here where this material is needed.

## Configuration

The main configuration file is `config.toml` (copied from `conf/app.example.toml` or environment-specific templates for development), containing:

- `[bot_delegation]` — `execution_timeout` controls the host-owned specialist run deadline. Omitted/empty uses `30m`; a non-negative Go duration such as `2h` overrides it, and explicit `0s` disables only this outer deadline. Negative/invalid values fail configuration loading. Restart Server after edits. Agent/provider deadlines and server shutdown still apply. An expired or canceled execution remains `unknown`, does not deliver a final result, and is never automatically rerun. This setting does not change delivery retries or the PC Agent profile.
- `[bot_delegation].result_summary_attempts` — positive automatic summary-attempt budget for the shared native saved-result delivery adapter (default `3`). New events persist the configured budget; existing snapshots remain unchanged. Legacy events without a snapshot use the current setting for future automatic attempts. Changing this setting never rearms `attention`. Explicit recovery uses the current saved event/attempt and terminal publication evidence, independently of this budget, and grants only one additional result-only summary.
- `[log]` — Logging configuration (level, format)
- `[server]` — HTTP listen address and optional `public_url` for the externally reachable Web origin (for example, `https://app.example.com`). Set `MEMOH_SERVER_PUBLIC_URL` to override it. Capability tools use this base URL for credential setup links and the MCP OAuth callback at `/api/oauth/mcp/callback`. Configure it for channel conversations; without it, setup links are relative and OAuth keeps the existing local callback default. Do not include credentials, query parameters, or a fragment.
- `[admin]` — Admin account credentials
- `[auth]` — JWT authentication settings
- `[database]` — Database backend selection (`postgres`)
- `[container]` — Workspace container backend selection (`docker`, `containerd`, `apple`) and common workspace image/data/bridge/CNI settings
- `[files]` enables native transfers when `originals_root` is configured. Product migration 0193 removes the registry columns introduced by product migration 0172. See [Native Runtime file-transfer configuration](device-transfer-setup.md).
- `[containerd]` / `[docker]` / `[apple]` — Backend-specific runtime configuration
- `[postgres]` — PostgreSQL connection
- `[qdrant]` — Qdrant vector database connection
- `[sparse]` — Sparse (BM25) search service connection
- `[channel]` — Channel service HTTP/RPC listen addresses (split mode)
- `[internal_rpc]` — Server↔Channel internal RPC targets and shared secret; empty secret selects the embedded all-in-one mode
- `[web]` — Web frontend address
- `[registry]` — Provider registry (`providers_dir` pointing to `conf/providers/`; speech, transcription and video templates only)
- `[model_catalog]` — Server-owned public model metadata (`url` and `cache_path`); see [Model catalog](model-catalog.md) for cache and Cloud compatibility behavior
- `[model_catalog_sync]` — Optional `provider_id` is the non-secret UUID of one existing Magpie provider, set by the system only after that identity has been verified. Empty or omitted disables automatic discovery. The server checks that the row exists, is enabled, and uses an OpenAI-compatible client before each sync; it never infers a provider from its name or URL. Disabling or deleting the provider takes effect on the next check. Changing or clearing the UUID requires a Server restart. This binding does not change the selected Bot model.
- `[agent.conversation_presence]` configures conversation presence. `[agent]` also accepts `effort_tiering` (`active` or `off`) and `sync_compaction` (`shadow`, `active`, or `off`).
- `[supermarket]` — Supermarket integration (base_url)

Provider YAML templates in `conf/providers/` define preset configurations for speech, transcription and video providers only. LLM providers come from the hand-written gallery in `apps/web/src/constants/model-sources.ts`; the server fetches, validates, converts and caches their [models.dev](https://models.dev) catalogs. Importing from the provider's own `/models` endpoint remains a separate action. Cloud managed providers retain their authenticated platform catalog.

Non-empty `files.originals_root` follows the existing `Config.resolvePaths`
convention: expand `~` / `~/...`, then resolve a relative path against the Server
process working directory at configuration load time, **not** the TOML file's
directory. Consumers receive that absolute path. Absolute paths keep their
location; an empty setting keeps legacy storage behavior. Changing the launch
working directory can therefore change a relative root on the next restart.
Use a stable working directory or an explicit deployment path. See
[data path contracts](data-path-resolution.md) for the separate Windows Pi layout.

Configuration templates available in `conf/`:
- `app.example.toml` — Default template
- `app.docker.toml` — Docker deployment
- `app.apple.toml` — macOS (Apple Virtualization backend)
- `app.windows.toml` — Windows

Development configuration in `devenv/`:
- `app.dev.toml` — Development (connects to devenv docker-compose)
