# Security policy

This is an unofficial project. Do not report security issues to the GPT Load
maintainers unless the issue is in GPT Load itself.

## Reporting

Open a private security advisory on the repository (GitHub → Security → Report a
vulnerability). If advisories are unavailable, contact the repository owner directly.
Please include:

* affected version/commit and Go version;
* the tool or route involved;
* a minimal reproduction (no real secrets, no customer data);
* impact assessment (secret disclosure, unauthorized mutation, availability).

Do not open a public issue for a suspected vulnerability, and never paste a real
`AUTH_KEY`, provider credential or access key into a report.

## Supported versions

Only the latest tagged release of this server is supported. Compatibility is pinned to
the GPT Load release listed in [docs/compatibility.md](docs/compatibility.md); an
unknown upstream release disables all non-read effects by design.

## Scope

In scope: this repository's Go code, its configuration handling, artifact store,
journal, destination policy and MCP surface.

Out of scope: GPT Load itself, the MCP client, the model, the operating system, and
attacks that require an already-compromised host or a stolen `AUTH_KEY`.
