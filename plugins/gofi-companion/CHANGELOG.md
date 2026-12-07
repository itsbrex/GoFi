# Changelog

## 1.3.0

- Notice a worker that died: its job is kept as `interrupted` and the lock is freed. Add `job_retry` to resume it under the same request ID.
- Queue further requests instead of refusing them (up to 10); the same link again returns `duplicate_of`.
- Retry network and provider failures by themselves with waits of 30 s, 2 min, 10 min, then 30 min for 24 h. Honor a provider's deadline in full. One request tests the provider for all waiting jobs.
- Hold jobs in `needs_auth` without provider requests while sign-in is broken; they run by themselves once it works.
- Read GoFi's `--result-json` and exit codes instead of scanning text. Report `verified_existing` and complete collections.
- Reuse a successful sign-in check for 10 minutes; use one time budget for sign-in, download and verification.
- Keep the Mac awake while GoFi runs.
- Use a stored install ID as the host identity; an ID issued by 1.2 is still accepted.
- Accept an output folder only inside the configured music folders.
- Add `pump`, an optional relay folder for requests from the phone (off by default) and a printed launch agent template.
- Write requests and receipts completely before any answer.

## 1.2.1

- Accept server-prefixed MCP tool names in the external UTCP integration check.
- Package the user-verified physical-phone reconnect workflow unchanged.

## 1.2.0

- Add automatic connection discovery for desktop and mobile sessions using an existing authorized Mac executor.
- Add MCP-to-CLI fallback during transport initialization only, plus CLI connect/jobs/resume commands.
- Bind downloads to a verified host and stable request ID; repeated requests recover receipts without another worker.
- Add reconnect, host mismatch and duplicate-request regressions, with scoped remote setup guidance.

## 1.1.0

- Add Codex, Claude Code and Cursor metadata, icons and marketplace catalogs.
- Add typed GoFi tools over native MCP and UTCP CLI transports.
- Package GoFi-specific code-mode-mcp and code-mode-cli runtimes with pinned dependencies.
- Export isolated mcp-bootstrap profiles and native UTCP configurations.
- Keep long downloads in private, serialized jobs with explicit verification receipts.
- Add offline transport, input safety, packaging and host manifest checks.

## 1.0.0

- Original local skills, authentication helpers and FLAC verification workflows.
