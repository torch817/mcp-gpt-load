# Third-party notices

`gpt-load-mcp` is distributed under the MIT License (see `LICENSE`). A compiled
binary contains the Go modules below; their licenses apply to those portions.
Every entry was verified against the `LICENSE` file shipped inside the exact
module version in `go.mod` (module cache), not from a project website. The
SHA-256 column is the hash of that file; verbatim copies live in `LICENSES/`.

## Summary

| Module | Version | License | Linkage | License file SHA-256 |
|---|---|---|---|---|
| `github.com/modelcontextprotocol/go-sdk` | `v1.9.0` | MIT / Apache-2.0 (transition) | direct | `af679003d933f045393a6a029f43da113f9ae364eac651d9ae268392985580f5` |
| `github.com/google/jsonschema-go` | `v0.4.3` | MIT | indirect | `2d56c53449691d85d9aea245eb8dac12713e9075d70d5557b82ae1e94805b357` |
| `github.com/segmentio/asm` | `v1.1.3` | MIT | indirect | `e2a78de21d6d8ded2dff0f3189cd32e011630d785da127ebfbc8949012c0947b` |
| `github.com/segmentio/encoding` | `v0.5.4` | MIT | indirect | `d6d71a1f7dc6539e371120cc7af6e3257e55ca79634d473211f217b8965b0f16` |
| `github.com/yosida95/uritemplate/v3` | `v3.0.2` | BSD-3-Clause | indirect | `0761aadfb1921103752869ee942d4a71bdd54494697684d4b13dc17ad9781191` |
| `golang.org/x/oauth2` | `v0.35.0` | BSD-3-Clause | indirect | `911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad` |
| `golang.org/x/sync` | `v0.20.0` | BSD-3-Clause | indirect | `911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad` |
| `golang.org/x/sys` | `v0.41.0` | BSD-3-Clause | indirect | `911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad` |
| `golang.org/x/time` | `v0.15.0` | BSD-3-Clause | indirect | `911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad` |

## Module notices

### `github.com/modelcontextprotocol/go-sdk` `v1.9.0`

- License: MIT / Apache-2.0 (transition)
- Copyright: Copyright (c) 2024-2025 Model Context Protocol a Series of LF Projects, LLC.
- Full text: [`LICENSES/modelcontextprotocol-go-sdk.txt`](LICENSES/modelcontextprotocol-go-sdk.txt)
- This module is in the MIT-to-Apache-2.0 licensing transition. Its
  `LICENSE` reproduces the transition statement, the Apache License 2.0, the
  MIT license for contributions that remain MIT, and the CC-BY-4.0 note for
  documentation. The module ships no `NOTICE` file; Apache-2.0 section 4(d)
  is therefore satisfied by reproducing the license text in full.

### `github.com/google/jsonschema-go` `v0.4.3`

- License: MIT
- Copyright: Copyright (c) 2025 JSON Schema Go Project Authors
- Full text: [`LICENSES/google-jsonschema-go.txt`](LICENSES/google-jsonschema-go.txt)

### `github.com/segmentio/asm` `v1.1.3`

- License: MIT
- Copyright: Copyright (c) 2021 Segment
- Full text: [`LICENSES/segmentio-asm.txt`](LICENSES/segmentio-asm.txt)

### `github.com/segmentio/encoding` `v0.5.4`

- License: MIT
- Copyright: Copyright (c) 2019 Segment.io, Inc.
- Full text: [`LICENSES/segmentio-encoding.txt`](LICENSES/segmentio-encoding.txt)

### `github.com/yosida95/uritemplate/v3` `v3.0.2`

- License: BSD-3-Clause
- Copyright: Copyright (C) 2016, Kohei YOSHIDA <https://yosida95.com/>. All rights reserved.
- Full text: [`LICENSES/yosida95-uritemplate.txt`](LICENSES/yosida95-uritemplate.txt)

### `golang.org/x/oauth2` `v0.35.0`

- License: BSD-3-Clause
- Copyright: Copyright 2009 The Go Authors.
- Full text: [`LICENSES/golang-x-oauth2.txt`](LICENSES/golang-x-oauth2.txt)
- The module archive contains no `PATENTS` file; only `LICENSE` was
  shipped, so no separate patent grant file is reproduced here.

### `golang.org/x/sync` `v0.20.0`

- License: BSD-3-Clause
- Copyright: Copyright 2009 The Go Authors.
- Full text: [`LICENSES/golang-x-sync.txt`](LICENSES/golang-x-sync.txt)
- The module also ships a `PATENTS` grant, reproduced in
  [`LICENSES/golang-patents.txt`](LICENSES/golang-patents.txt).

### `golang.org/x/sys` `v0.41.0`

- License: BSD-3-Clause
- Copyright: Copyright 2009 The Go Authors.
- Full text: [`LICENSES/golang-x-sys.txt`](LICENSES/golang-x-sys.txt)
- The module also ships a `PATENTS` grant, reproduced in
  [`LICENSES/golang-patents.txt`](LICENSES/golang-patents.txt).

### `golang.org/x/time` `v0.15.0`

- License: BSD-3-Clause
- Copyright: Copyright 2009 The Go Authors.
- Full text: [`LICENSES/golang-x-time.txt`](LICENSES/golang-x-time.txt)
- The module also ships a `PATENTS` grant, reproduced in
  [`LICENSES/golang-patents.txt`](LICENSES/golang-patents.txt).

## Scope note

No GPT Load (upstream) source code is copied into this repository or binary; the
server talks to GPT Load over its documented HTTP API. The upstream project is
MIT-licensed (`Copyright (c) 2025-2026 GPT-Load Contributors`) and is not
redistributed here.
