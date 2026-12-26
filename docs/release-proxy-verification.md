# Verify a published Go module release

A canonical GitHub release and its availability through the public Go module proxy are separate facts. A release tag is never moved or recreated to retry propagation.

The core and nested-module release workflows first publish and read back their canonical tag, then run `scripts/verify-go-proxy-release.sh` against the exact signed source commit. The verifier only reads GitHub's canonical tag, commit, published release and tagged module manifest. It checks the public proxy version/origin and independently downloads the exact module through the official Go proxy and checksum database in an isolated cache. An exact verified result is required before cascading that version to consumers.

If the canonical release is published but the proxy is not yet visible, the verifier reports `proxy_visibility=pending` after six bounded attempts (five backoffs of 15, 30, 60, 120 and 240 seconds). It never retries an identity mismatch, malformed response, or failed checksum verification. The original release workflow can therefore fail its verification step even though the canonical release exists.

After allowing propagation, use the **Verify Published Go Release** workflow on `main`, with the existing canonical `tag` and its expected exact signed `source_sha`. That workflow has read-only contents permission and cannot publish, replace or delete a tag or release. Do not rerun the mutating release workflow just to retry visibility. A successful verification reports `proxy_visibility=verified` with the exact module path, version, source SHA and Go checksums; if it is still pending or fails identity verification, keep downstream adoption held.

This verifier covers the root and independently versioned `modules/` packages. CLI release orchestration remains separate.
