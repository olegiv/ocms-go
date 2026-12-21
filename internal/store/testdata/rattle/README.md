# Blog ordering reference

[Issue #259](https://github.com/olegiv/ocms-go/issues/259) uses the checked Rattle implementation by Claude Code (candidate A, round 9). Its CLI, algorithm, specifications and AnTT proofs are frozen in [A9.sha256](A9.sha256). Only tests use this directory.

## Ordinary tests

From the oCMS root, run `go test -count=1 -run '^TestBlog' ./internal/store ./internal/handler`. The store test reads [blog_rattle.json](../blog_rattle.json). Its 302 recorded replies came from the confirmed A9 CLI, covering 39 fixed requests and 263 generated requests. Duplicate input sets share a single entry. The Go test loads each snapshot into a migrated SQLite database and compares the resulting count and ordered page IDs. No external executable is required.

All test data is synthetic. No production database, real article content or user information was used to generate these fixtures.

Each key contains the signed ID, a 0 or 1 date flag, Unix seconds and nanoseconds. The CLI accepts the repetition count, one-based page, page size, key count and flattened keys, then prints one ID per line. Preserve integer precision when reading the JSON. Two extreme Unix seconds exceed SQLite's calendar domain. The test substitutes years 1000 and 9000 only on the database side, preserving rank and fractional seconds. All other keys use their original instants.

The core ranks already eligible keys. Separate tests check visibility, time boundaries, totals, the read snapshot, language selection and the rendered blog.

## Live comparison

Use the Linux Rattle Bazel workspace at revision `3237c1496bb7566637d2bacf51c67d8c984d4e56` with Bazel 9.3.1. Set `RATTLE` to the absolute directory containing `bazel/rules.bzl`. From the oCMS root, use a fresh package directory in that workspace.

```bash
set -eu
ref=internal/store/testdata/rattle
pkg="ocms_blog_reference_$$"
mkdir "$RATTLE/$pkg"
cp -R "$ref"/{BUILD.bazel,A9.sha256,src,specs,proofs} "$RATTLE/$pkg/"
(cd "$RATTLE/$pkg" && sha256sum -c A9.sha256)
(cd "$RATTLE" && bazel build "//$pkg:feed")
OCMS_RATTLE_FEED="$RATTLE/bazel-bin/$pkg/feed" \
  go test -count=1 -v -run '^TestBlogRattleReference$' ./internal/store
```

Use a trusted executable built from these sources. The live run checks every recorded answer against the executable as well as SQLite. A failed launch or mismatch fails the test. To run in a separate guest, compile the store tests with `go test -c` for the guest platform and copy the test binary and `testdata/blog_rattle.json` to the guest, preserving the relative fixture path. Run the binary from that directory with `OCMS_RATTLE_FEED` set and `-test.run '^TestBlogRattleReference$' -test.v`.

The confirmed executable used during the pilot had SHA-256 `15f24305c1ca73e72fb8c0014f6092659339d226044ae95f4acc46c9170b1240`. Rebuilding under another Bazel package name may change binary hashes. Review discrepancies against the ordering specification before changing any recorded answer.
