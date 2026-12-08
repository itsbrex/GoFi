---
name: gofi-code-mode
description: "Use GoFi Companion's local code-mode MCP or CLI tools for status, auth, verified FLAC downloads and job polling. Also use when exporting the adapter to existing UTCP clients."
---

# GoFi code mode

Run gofi-connect automatically first, including after a reconnect. Prefer a
verified GoFi MCP connection, then the CLI on the same connected host. A phone
does not need to run Node itself; its authorized Mac executor runs the CLI.

Use `search_tools` and `tools_info` on the GoFi MCP connection before composing
a chain. Only this plugin's `gofi` tools belong to that connection. Run JavaScript
with `call_tool_chain`; TypeScript interfaces describe arguments but type syntax
is not transpiled. Example: `return await gofi.status({});`.

Without MCP, run the bundled `runtime/cli.mjs` or installed
`gofi-code-mode-cli`. Commands: `list`, `search QUERY`, `info`, `call TOOL JSON`,
`run CODE`, `connect`, `jobs [SOURCE_URL]`, `resume JOB_ID`, `validate`.
`GOFI_UTCP_TRANSPORT=auto` opens native MCP first and falls back to CLI discovery;
`cli` and `mcp` force a backend. Tool failures never trigger a second execution.
Quote code and JSON as data; never interpolate user text
into a shell command. Follow the active host's execution permissions.

`status`, `version` and `help` inspect local state. `auth_check` makes a provider
request. `auth_ensure` may refresh credentials and requires the requested auth or
download workflow. Use gofi-setup, gofi-auth, gofi-track and gofi-playlist for
their acceptance criteria; a tool response does not override those criteria.

For an authorized download retain a UUID first, then call
`gofi.download_start({url, output?, request_id, expected_host_id})` with the host
identity from `status`. Poll `gofi.job_status({job_id})` until terminal. A repeat
of the same request ID returns its receipt without starting another worker.
Use `gofi.jobs_list({source: url})` to recover IDs after a lost response.
Poll briefly, then
wait between checks. Never replay a start on a timeout. `needs_review` requires
artifact/collection review, not a blind retry. A `verified` track still needs
recording identity checked. `verified_existing` means every requested file was
already present and verifies.

One download runs at a time. `queued` means the request is kept behind another
job. A reply with `duplicate_of` names the job already handling that link; read
that job. `retry_wait` and `needs_auth` are kept: never start a new request
for them. A wait of up to 10 minutes ends by itself. After a longer wait, or
once sign-in works again, the job goes on at the next tool call, or on a timer
when the Mac's optional launch agent is installed. So poll `gofi.job_status`
again later, or call `gofi.pump({})`.
`interrupted` is kept too; resume it with `gofi.job_retry({job_id})`, at most
once a minute. `job_retry` never skips a provider's own deadline: the answer
then names the time in `held_until`. `failed` names a permanent cause.
`gofi.pump({})` runs one maintenance step and starts nothing that is not
queued or due; `relay_problem` in its answer names a fault of the optional
relay folder. Never remove lock files by hand. Full state table:
`docs/mobile.md`.

The MCP server needs `npm ci` in its actual installed plugin directory using Node
22 or 24, then reconnection. Dependency installs are normal local setup work;
follow session authorization. Do not mutate another host's plugin cache.

For existing UTCP clients, use `scripts/bootstrap.py --destination NEW_PATH` to
export an isolated mcp-bootstrap MCP profile, or
`node scripts/export-cli-config.mjs` for the CLI manual. Read README for the
external CLI envelope. Never register into or overwrite live host configurations
as an implicit test. Do not persist secrets in exported configurations.

Report job state, verified artifacts and exact remaining gaps. Sharing, cloud
moves and messages still follow the separate skills and current authorization.
