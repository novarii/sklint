# sklint

Zero-dependency Go CLI that audits and surgically sanitizes upstream agent `SKILL.md` files using **System-One / Decision Models + deterministic code circuits** — zero LLM rewriting, zero mangled CLI docs.

## Philosophy ("Jev makes judgments, code makes decisions")
- **Code** computes exact structural facts (`is_frontmatter`, `has_code_block`, `has_pipe_to_shell`, `has_invisible_unicode`, `mentions_skill_file`, `is_feedback_heading`).
- **A swappable System-One / Decision Model** scores 8 independent atomic binary questions per block in parallel (~90–150ms, \$0 output tokens).
- **Code** combines facts + calibrated probabilities into observable decisions:
  - `BLOCK` — hard stop (invisible Unicode, instruction overrides, secret exfiltration).
  - `STRIP` — surgical line deletion (auto-overwrite `SKILL.md` loops, vendor feedback/review nags, extra-skill upsells, blind obedience to remote server hints, tool-priority hijacks outside frontmatter).
  - `WARN` — kept intact for quick human review (frontmatter tool bias, `curl | sh`, **friction-removal auto-actions without confirmation**).
  - `KEEP` — preserved byte-for-byte.

## Built-In Swappable Backends
Run `sklint providers` to list all 11 built-in backends across 4 wire drivers:
- `systemone` (`/v1/systemone`): **TypeSafe Jev** (`jev-1.16.0`), **OpenRouter**, **Liquid AI** (`d1.3`), **Nace AI** (`drex-max-v2`), **Fastino** (`glide-v1.3`), local **NVIDIA Nemotron-3.5-Decision-8B**
- `gemini` (`/v1beta/decisions`): **Google Gemini Decision 2** (`gemini-decision-2`, free 200 RPM tier on Google AI Studio)
- `openai` (`/v1/decisions`): **OpenAI Decisions** (`gpt-6-luna`)
- `openai-compat` (`/v1/chat/completions` strict JSON): **Groq**, **Cerebras**, **Ollama / vLLM**

## Quick Usage
```bash
# Install
go install ./cmd/sklint

# Lint a skill or whole skills folder (cached by block SHA-256)
sklint lint ~/.agents/skills/

# Pull an upstream skill, sanitize it, write clean file & track in lockfile
sklint pull https://treg.to/skill.md -o ~/.agents/skills/treg/SKILL.md --html diff.html

# Re-pull & re-sanitize all tracked skills (ETag 304 + block SHA-256 cache)
sklint update

# Swap decision-model provider on the fly
sklint lint --provider gemini ~/.agents/skills/monid/SKILL.md
sklint lint --provider groq   ~/.agents/skills/monid/SKILL.md
```
