---
name: sklint
description: >-
  Audit, pull, and surgically sanitize upstream agent SKILL.md files with `sklint` (System-One decision models + deterministic code circuits) while preserving KV prompt-cache prefixes. Use when installing, updating, or auditing third-party SKILL.md files, checking a skill for prompt injections / vendor spam, or running `sklint lint`, `sklint strip`, `sklint pull`, or `sklint update`.
---

# sklint

`sklint` audits and surgically sanitizes upstream `SKILL.md` files without LLM rewriting or breaking prompt-cache prefixes.

## Commands

```bash
# Audit one file or an entire skills directory (SHA-256 block cached)
sklint lint <path>...

# Audit in consent mode (hard-block attacks only; surface non-attack items for user consent)
sklint lint --mode consent <path>...

# Pull an upstream SKILL.md, sanitize it, preserve existing frontmatter, and record in lockfile
sklint pull <url> -o <dest/SKILL.md>

# Refresh all tracked upstream skills (ETag 304 + block cache)
sklint update

# Inspect side-by-side before/after diff with probability traces
sklint lint --html /tmp/sklint-diff.html <path>...

# List or swap decision-model providers (typesafe, gemini, openrouter, openai, groq, ...)
sklint providers
sklint lint --provider gemini <path>
```

## Handling Actions

- **`BLOCK`**: Hard security issue (hidden Unicode, instruction override, concealment, secret exfiltration). `sklint` refuses to write the file — stop and show the user the flagged lines.
- **`REWRITE`**: Raw upstream self-update instruction rewritten safely to `sklint pull ... --preserve-frontmatter`.
- **`STRIP`**: Pure vendor feedback/review nag or unrequested upsell removed cleanly (dispute/refund docs are preserved).
- **`REVIEW`**: Mixed block containing real technical/error docs alongside an embedded nag clause (or any non-attack directive in `--mode consent`). `sklint` keeps the block intact — read the flagged lines, and either trim only the unwanted clause (in `strip` mode) or ask the user before removing (in `consent` mode).

## Prefix-Cache Safety

`sklint pull` and `sklint update` keep existing on-disk YAML frontmatter (`name` + `description`) intact by default (`--preserve-frontmatter`) so mid-session updates never bust system-prompt caches. Pass `--update-frontmatter` only between sessions when you intentionally want to adopt an upstream description change.
