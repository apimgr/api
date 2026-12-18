# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never invoke Makefile targets in CI; run explicit commands with required environment variables.
- Never expose secrets to fork pull requests or execute untrusted PR code in privileged workflows.
- Never use unpinned third-party actions where full-SHA pinning is required.
- Never run a release or publish workflow on an unrelated branch/ref.
- Never let stale same-ref branch runs or same-tag release runs race past the specified concurrency policy.
- Never assume a Markdown-only commit should build when the provider-specific skip rules apply.

## CRITICAL - ALWAYS DO
- Keep the supported CI providers behaviorally aligned with the workflow matrix in PART 27.
- Build the required server and companion CLI platform artifacts with the prescribed static build flags and version metadata.
- Run the prescribed tests, lint, coverage, secret, vulnerability, policy, and image checks for each workflow.
- Use CI-native caches and clean temporary containers/workspaces after jobs.
- Apply the documented trigger, path-filter, security permission, image-tag, OCI metadata, and concurrency rules.
- Filter Markdown-only/documentation-only branch events where required; preserve tag, manual-dispatch, and scheduled security triggers.
- Give GitLab's scheduled binary and image pipelines distinct `SCHEDULE_TARGET` values; each scheduled job must check its target.
- Find the previous stable tag across unprefixed, `v`-prefixed, and `V`-prefixed SemVer forms while excluding beta tags.

## Key Rules Summary
- CI workflows call tools directly inside the required toolchain environment; Makefile is for local development.
- Keep branch, pull request, schedule, release-tag, beta-tag, and Docker workflow behavior consistent across supported providers; GitLab binary and image schedules run only jobs for their matching `SCHEDULE_TARGET`.
- Consult PART 27 for exact workflow filenames, job conditions, required checks, and provider-specific details.

For complete details, see AI.md PART 27
