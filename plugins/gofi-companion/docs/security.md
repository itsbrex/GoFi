# Dependency and execution notes

Audit date: 2026-11-08. `npm audit --omit=dev` reports one upstream advisory,
[GHSA-mrhx-c7xc-m3w5](https://github.com/advisories/GHSA-mrhx-c7xc-m3w5), through
`@utcp/sdk@1.2.0`'s Zod 3 dependency. npm counts five affected packages: Zod,
the SDK and the three UTCP transports/engine dependencies. No compatible
automatic fix is offered; the advisory lists Zod 4.6.6 as the fixed version,
outside the SDK's declared Zod 3 range. This is an open dependency risk, not a
clean audit. Recheck a compatible SDK update before registry publication.

The advisory concerns resource exhaustion during collection validation. This
plugin registers only its eleven bundled tools and a fixed local manual. It
does not accept caller-supplied manuals or arbitrary shell templates. Tool inputs
are checked with AJV; code length, process output and execution time are bounded.
Those limits reduce exposure but do not fix the dependency or claim that an
untrusted local caller cannot exhaust resources. The runtimes are local stdio
tools, not a network service or a multi-tenant sandbox.

The CLI transport carries arguments in one quoted JSON envelope. It returns
explicit `ok/result/error` fields because UTCP's CLI protocol does not reject
all subprocess failures. The wrappers translate those into tool/CLI errors.
Raw authentication output is withheld. Job requests omit URL queries/fragments,
and receipts use private file modes. Jobs run one at a time behind an exclusive
lock; further requests wait in a queue of at most 10. A worker that died is
noticed by its process, its command line and its heartbeat. Its job is kept as
`interrupted`, and nothing replays it without `job_retry`. A process is only
ever stopped when the process list shows it belongs to that job.

`download_start` accepts an output folder only inside the music folders
configured on the Mac (the profile's track and playlist folders and
`output_roots`), after resolving links. The optional relay folder can only ask
for one download of an allow-listed music link; see [mobile](mobile.md).

The relay folder is synced from other devices, so its content is not trusted.
Its four folders must be plain folders, and only plain files in the inbox are
read: a link is never followed and a folder is never moved. A rejected file is
stored under a name the Mac makes, unless its name is already a lowercase
request ID. A check and the use that follows it are two steps, so a link that
is swapped in between them is not caught; whoever can do that can already
write into the owner's private synced folder. A fault of the relay folder is
reported in the `pump` answer and never stops direct requests.

Native dependency installation is restricted to `isolated-vm@6.0.2` by the
source package's `allowScripts` policy on npm versions supporting that field.
Downstream projects control their own install policies. No global npm settings
are changed. No credentials, user music, caches or job state belong in archives.

Connection routing performs read-only probes before choosing a host. A host fingerprint is a routing check, not authentication. Mobile workflows retain a UUID request ID before starting; matching repeats return the same persisted receipt, while changed requests are rejected. Transport fallback stops once a client is returned and never retries tool calls. Remote executor access uses the user's existing authorized service and permissions; pairing is not granted by installing this package.
