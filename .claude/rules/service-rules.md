# Service Rules (PART 23, 24)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never assume a service manager is available or run manager-specific commands without detecting the platform/context.
- Never leave service execution permanently privileged unless an explicit documented exception applies.
- Never install or overwrite service files outside the documented install/uninstall lifecycle.
- Never make service installation silently destructive or omit actionable errors.

## CRITICAL - ALWAYS DO
- Support the service managers and operating systems specified in PARTs 23–24.
- Detect the active manager and choose foreground/daemon behavior according to the documented rules.
- Create service files with correct paths, ownership, permissions, restart behavior, and graceful shutdown integration.
- Keep service install, status, start, stop, restart, and removal behavior consistent with the binary CLI.

## Key Rules Summary
- PART 23 defines privilege escalation and service lifecycle behavior.
- PART 24 defines supported service-manager/platform integration and required service artifacts.

For complete details, see AI.md PART 23, 24
