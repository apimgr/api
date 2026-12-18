# Frontend Rules (PART 16)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never require JavaScript for core flows; render pages on the server and use JS only as progressive enhancement.
- Never render unescaped user content or include untranslated human-readable strings.
- Never omit accessible labels, keyboard behavior, focus handling, skip navigation, or theme support.
- Never enable tracking or non-essential cookies contrary to consent and privacy configuration.
- Never invent a preference or consent behavior that conflicts with explicit route-specific rules.

## CRITICAL - ALWAYS DO
- Build a mobile-first, server-rendered interface with accessible forms and navigation.
- Translate all visible text through the shared locale system and honor the documented language fallback.
- Support dark, light, and automatic themes using the project design tokens and accessible contrast.
- Keep cookie consent, privacy copy, and tracking controls consistent with runtime privacy configuration.
- Maintain matching web pages for UI-backed API features and keep them functional without JavaScript.
- Keep JavaScript limited to `static/js/app.js` and IDEA.md-declared page/component modules; live updates use EventSource or the notification WebSocket, never polling.
- Keep labels within `min(8rem, 100%)` and wrap only at word boundaries; long values use the specified wrapping or overlay-address scroll box.
- On Tor/I2P, render operator-authored clearnet links as plain text while preserving relative and same-overlay links.

## Key Rules Summary
- PART 16 defines the browser surface, navigation, themes, responsive behavior, consent, and accessibility requirements.
- Apply route-specific exceptions exactly as written; for example, the explicit preferences-page consent suppression remains in force.

For complete details, see AI.md PART 16
