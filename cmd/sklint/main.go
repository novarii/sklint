package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/novarii/sklint/internal/cache"
	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
	"github.com/novarii/sklint/internal/markdown"
	"github.com/novarii/sklint/internal/redact"
	"github.com/novarii/sklint/internal/render"
	"github.com/novarii/sklint/internal/upstream"
)

type commonFlags struct {
	provider    string
	model       string
	baseURL     string
	apiKey      string
	mode        string
	concurrency int
	timeoutSec  int
	maxRetries  int
	noCache     bool
	htmlOut     string
	jsonOut     bool
	verbose     bool
	ci          bool
	lockfile    string
}

func bindCommon(fs *flag.FlagSet, f *commonFlags) {
	fs.StringVar(&f.provider, "provider", "", "Decision-model provider (typesafe, gemini, openrouter, openai, liquid, nace, fastino, nemotron, groq, cerebras, openai-compat)")
	fs.StringVar(&f.model, "model", "", "Override model ID (default per provider)")
	fs.StringVar(&f.baseURL, "base-url", "", "Override provider endpoint URL")
	fs.StringVar(&f.apiKey, "api-key", "", "Override API key (defaults to provider env var)")
	fs.StringVar(&f.mode, "mode", "strip", "Policy mode: strip (auto-rewrite self-updates & strip spam) or consent (block pure attacks only; surface rest for user consent)")
	fs.IntVar(&f.concurrency, "concurrency", 24, "Max concurrent block evaluations")
	fs.IntVar(&f.timeoutSec, "timeout", 30, "Per-request timeout in seconds")
	fs.IntVar(&f.maxRetries, "retries", 5, "Max upstream retries with jittered exponential backoff")
	fs.BoolVar(&f.noCache, "no-cache", false, "Bypass SHA-256 disk cache")
	fs.StringVar(&f.htmlOut, "html", "", "Write side-by-side Before/After HTML diff to path")
	fs.BoolVar(&f.jsonOut, "json", false, "Emit JSON report to stdout")
	fs.BoolVar(&f.verbose, "verbose", false, "Print KEEP blocks in terminal output")
	fs.BoolVar(&f.ci, "ci", false, "Exit 3 on any BLOCK finding (lint: also STRIP or REWRITE; update: any blocked skill)")
	fs.StringVar(&f.lockfile, "lockfile", defaultLockfile(), "Lockfile path for pull/update tracking")
}

// parseFlags binds the common flags and a command's own (extra), parses args
// and expands ~/ in path flags.
func parseFlags(name string, args []string, extra func(*flag.FlagSet)) (*flag.FlagSet, commonFlags, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	if extra != nil {
		extra(fs)
	}
	ordered, err := reorderFlags(fs, args)
	if err == nil {
		err = fs.Parse(ordered)
	}
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		return nil, cf, usageError("%v", err)
	}
	cf.lockfile = upstream.ExpandPath(cf.lockfile)
	cf.htmlOut = upstream.ExpandPath(cf.htmlOut)
	return fs, cf, nil
}

// frontmatterFlags are pull/update's --preserve-frontmatter and
// --update-frontmatter.
type frontmatterFlags struct {
	preserve bool
	update   bool
}

func (f *frontmatterFlags) bind(fs *flag.FlagSet) {
	fs.BoolVar(&f.preserve, "preserve-frontmatter", true, "Preserve existing on-disk YAML frontmatter when updating an existing skill (protects harness prompt caches)")
	fs.BoolVar(&f.update, "update-frontmatter", false, "Overwrite on-disk YAML frontmatter with upstream changes (overrides --preserve-frontmatter)")
}

// keepExisting reports whether the on-disk frontmatter is kept.
func (f frontmatterFlags) keepExisting() bool { return f.preserve && !f.update }

// semaphore bounds concurrent block evaluations across all documents.
func (f commonFlags) semaphore() chan struct{} {
	return make(chan struct{}, max(f.concurrency, 1))
}

// reorderFlags moves flags appearing after positional arguments ahead of them so
// `sklint pull <url> -o <dest>` works just like `sklint pull -o <dest> <url>`.
// Everything after `--` is positional; the result always ends the flags
// with `--`, so a positional is never parsed as one. A flag that takes a
// value but has none (it ends the arguments, or `--` follows) is an error.
func reorderFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || len(a) == 1 {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		fl := fs.Lookup(strings.TrimLeft(a, "-"))
		if fl == nil || strings.Contains(a, "=") {
			continue
		}
		if bf, ok := fl.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 == len(args) || args[i+1] == "--" {
			return nil, fmt.Errorf("flag needs an argument: %s", a)
		}
		// `--name --dry-run`: the value is missing, not "--dry-run". A value
		// that looks like a flag must be given as --name=--dry-run.
		if v := args[i+1]; len(v) > 1 && strings.HasPrefix(v, "-") {
			k, _, _ := strings.Cut(strings.TrimLeft(v, "-"), "=")
			if fs.Lookup(k) != nil {
				return nil, fmt.Errorf("flag needs an argument: %s (got flag %s; use %s=%s for that value)", a, v, a, v)
			}
		}
		i++
		flags = append(flags, args[i])
	}
	return append(append(flags, "--"), pos...), nil
}

func defaultLockfile() string {
	if p := strings.TrimSpace(os.Getenv("SKLINT_LOCKFILE")); p != "" {
		return upstream.ExpandPath(p)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "sklint", "lock.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "sklint", "lock.json")
}

// lazyJudge resolves provider metadata immediately (for cache keys) but defers
// API key resolution (e.g. Doppler subprocess) & HTTP client setup until the first cache miss.
type lazyJudge struct {
	cfg  judge.Config
	once sync.Once
	real judge.Judge
	err  error
}

// CacheID names the judging configuration for cache keys: provider plus any
// overridden endpoint, so a different server never reuses another's answers.
func (l *lazyJudge) CacheID() string {
	if l.cfg.BaseURL != "" {
		// Hashed: the URL may be long or carry credentials, and this name ends
		// up in cache paths and the lockfile.
		return l.cfg.Provider + "@" + upstream.SHA256Hex(l.cfg.BaseURL)[:16]
	}
	return l.cfg.Provider
}

func newLazyJudge(cf commonFlags) (*lazyJudge, error) {
	prov := cf.provider
	if prov == "" {
		prov = judge.AutoDetectProvider()
	}
	spec, ok := judge.LookupProvider(prov)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (run `sklint providers` to list supported backends)", prov)
	}
	mod := cf.model
	if mod == "" {
		mod = spec.DefaultMod
	}
	return &lazyJudge{
		cfg: judge.Config{
			Provider:   spec.Name,
			Model:      mod,
			BaseURL:    cf.baseURL,
			APIKey:     cf.apiKey,
			Timeout:    cf.timeout(),
			MaxRetries: cf.maxRetries,
		},
	}, nil
}

func (l *lazyJudge) Provider() string { return l.cfg.Provider }
func (l *lazyJudge) Model() string    { return l.cfg.Model }

// errorReport is the report entry for a document that could not be judged.
func (l *lazyJudge) errorReport(label, source, msg string) render.Report {
	return render.Report{Label: label, Source: source, Provider: l.Provider(), Model: l.Model(), Error: msg}
}

func (l *lazyJudge) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (judge.Result, error) {
	l.once.Do(func() {
		l.real, l.err = judge.New(l.cfg)
	})
	if l.err != nil {
		return judge.Result{}, l.err
	}
	return l.real.Evaluate(ctx, b, qs)
}

func usage() {
	fmt.Fprintln(os.Stderr, `sklint — fast, zero-dependency SKILL.md sanitizer (System-One judgments + deterministic code circuit)

Usage:
  sklint lint   [flags] <file-or-dir>...           Scan skills and report BLOCK / REWRITE / STRIP / REVIEW findings
  sklint strip  [flags] [-w | -o <out>] <file>...  Surgically strip flagged vendor nudges without rewriting docs
  sklint pull   [flags] <url> -o <dest>            Fetch upstream SKILL.md, sanitize, write & record in lockfile
  sklint update [flags]                            Re-pull & re-sanitize all tracked skills in lockfile
  sklint providers                                 List built-in swappable decision-model backends
  sklint cache clear                               Clear block-level SHA-256 disk cache`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "lint":
		err = runLint(args, false)
	case "strip":
		err = runLint(args, true)
	case "pull":
		err = runPull(args)
	case "update":
		err = runUpdate(args)
	case "providers":
		err = runProviders(args)
	case "cache":
		err = runCache(args)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		code := 1
		var ee exitError
		if errors.As(err, &ee) {
			code = ee.code
		}
		fmt.Fprintf(os.Stderr, "sklint: %s\n", render.Safe(err.Error()))
		os.Exit(code)
	}
}

// exitError carries a specific exit status (3: --ci policy failure) back to
// main, so deferred cleanup runs before the process exits.
type exitError struct {
	code int
	msg  string
}

func (e exitError) Error() string { return e.msg }

// printOut writes s to stdout, returning a failed write.
func printOut(s string) error {
	if _, err := io.WriteString(os.Stdout, s); err != nil {
		return fmt.Errorf("writing output: %w", err)
	}
	return nil
}

// usageError is a command-line mistake: exit 2, before anything runs.
func usageError(format string, a ...any) error {
	return exitError{2, fmt.Sprintf(format, a...)}
}

// isHelp reports a help flag.
func isHelp(a string) bool { return a == "-h" || a == "-help" || a == "--help" }

func runProviders(args []string) error {
	if len(args) == 1 && isHelp(args[0]) {
		return printOut("usage: sklint providers   (list the built-in decision-model backends)\n")
	}
	if len(args) > 0 {
		return usageError("providers takes no arguments or flags (got %q)", args[0])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-14s %-14s %-28s %-20s %s\n", "PROVIDER", "DRIVER", "DEFAULT MODEL", "ENV VAR", "NOTES")
	for _, p := range judge.BuiltinProviders {
		fmt.Fprintf(&b, "%-14s %-14s %-28s %-20s %s\n", p.Name, p.Driver, p.DefaultMod, p.EnvKey, p.Description)
	}
	return printOut(b.String())
}

func runCache(args []string) error {
	// Help anywhere (`cache clear --help`) only prints help: nothing is cleared.
	if slices.ContainsFunc(args, isHelp) {
		return printOut("usage: sklint cache          print the cache directory\n       sklint cache clear    clear sklint's cached judgments\n")
	}
	switch {
	case len(args) == 0:
		return printOut("cache dir: " + render.Safe(cache.DefaultDir()) + "\n")
	case args[0] != "clear":
		return usageError("unknown cache command %q (expected: sklint cache [clear])", args[0])
	case len(args) > 1:
		return usageError("cache clear takes no arguments (got %q)", args[1])
	}
	if err := cache.New("").Clear(); err != nil {
		return err
	}
	return printOut("cache cleared: " + render.Safe(cache.DefaultDir()) + "\n")
}

// resolveSkillFiles lists the SKILL.md files under the targets. Symlinked
// skill directories directly in a scanned directory are followed (once each,
// cycles included); deeper directory links must stay inside the directory
// being walked. Inside a directory scan, a SKILL.md that is a symlink to a
// file outside its own skill directory, or not a regular file, is skipped
// with a warning: auditing an untrusted checkout must not read (or send to
// the judge) unrelated files.
func resolveSkillFiles(targets []string) ([]string, error) {
	files, _, err := resolveSkillFilesSkipped(targets)
	return files, err
}

// resolveSkillFilesSkipped also returns SKILL.md candidates it could not or
// would not audit: an audit that skipped one is incomplete.
func resolveSkillFilesSkipped(targets []string) ([]string, []string, error) {
	found, err := scanSkills(targets)
	var shown []string
	for _, f := range found.files {
		shown = append(shown, f.shown)
	}
	return shown, found.skipped, err
}

// skillFile is a SKILL.md a scan found: the physical path it walked (read
// and written) and the path as the user would name it (for messages).
type skillFile struct{ path, shown string }

type scanResult struct {
	files   []skillFile
	skipped []string // candidates not audited
	// hardLinks: pairs of distinct entries that are one file; audited
	// once, but never written in place.
	hardLinks []string
}

// scanSkills is resolveSkillFiles with physical paths, skips and hard links.
func scanSkills(targets []string) (scanResult, error) {
	var res scanResult
	skip := func(format, shown string) {
		msg := fmt.Sprintf(format, render.Safe(shown))
		fmt.Fprintln(os.Stderr, "sklint: "+msg)
		res.skipped = append(res.skipped, msg)
	}
	// Each target is its own root with its own traversal policy (which
	// directories it has seen, which links it may follow); only the files
	// found are deduplicated, so the order of the targets doesn't matter.
	var seenDir map[string]bool
	seenFile := map[string]bool{}
	type seen struct {
		fi    os.FileInfo
		real  string
		shown string
	}
	var seenInfo []seen
	add := func(p, shown string) {
		real, err := absReal(p)
		if err != nil {
			real = upstream.Canonical(p)
		}
		if seenFile[real] {
			return
		}
		seenFile[real] = true
		// One file under two names (SKILL.md and skill.md on a
		// case-insensitive volume, hard links) is audited once.
		if fi, err := os.Stat(p); err == nil {
			for _, o := range seenInfo {
				if !os.SameFile(o.fi, fi) {
					continue
				}
				if !(strings.EqualFold(o.real, real) && caseInsensitiveAt(real)) {
					res.hardLinks = append(res.hardLinks, fmt.Sprintf("%s and %s are hard links to the same file; sanitize one and re-link", o.shown, shown))
				}
				return
			}
			seenInfo = append(seenInfo, seen{fi, real, shown})
		}
		res.files = append(res.files, skillFile{p, shown})
	}
	// walk scans dir (the physical path; display is how it is shown).
	// bound is the directory links must stay inside: the scanned directory,
	// or a linked skill directory's own real path once we followed it out
	// of there. top marks the scanned directory itself, whose direct
	// children may link anywhere (the `npx skills add` layout).
	var walk func(dir, display, bound string, top bool) error
	walk = func(dir, display, bound string, top bool) error {
		real, err := absReal(dir)
		if err != nil {
			return err
		}
		if seenDir[real] {
			return nil
		}
		seenDir[real] = true
		return filepath.WalkDir(real, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// Shown under the name the user gave, never collapsed lexically
			// (`link/../demo` is not `demo`).
			shown := display
			if rel, _ := filepath.Rel(real, p); rel != "." {
				shown = strings.TrimSuffix(display, string(filepath.Separator)) + string(filepath.Separator) + rel
			}
			isSkillMD := strings.EqualFold(d.Name(), "SKILL.md")
			if d.IsDir() {
				if p != real && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "__pycache__") {
					return filepath.SkipDir
				}
				if p != real {
					if rp, err := absReal(p); err == nil {
						seenDir[rp] = true
					}
				}
				return nil
			}
			inTop := top && filepath.Dir(p) == real
			if d.Type()&os.ModeSymlink != 0 {
				fi, err := os.Stat(p)
				if err != nil {
					// A broken SKILL.md, or a broken linked skill directory in
					// the scanned directory, is a skill we could not audit.
					// Other dangling links (assets, .venv) don't matter.
					if isSkillMD || inTop {
						skip("skipping broken symlink %s", shown)
					}
					return nil
				}
				if fi.IsDir() {
					target, terr := absReal(p)
					if terr != nil {
						return nil
					}
					if within(target, bound) {
						return walk(p, shown, bound, false)
					}
					if inTop {
						// An installed skill linked from elsewhere: followed,
						// but said out loud, and its own links stay inside it.
						fmt.Fprintf(os.Stderr, "sklint: following %s -> %s (outside the scanned directory)\n", render.Safe(shown), render.Safe(target))
						return walk(p, shown, target, false)
					}
					fmt.Fprintf(os.Stderr, "sklint: not following %s (directory symlink leaving the scanned directory)\n", render.Safe(shown))
					return nil
				}
			}
			if !isSkillMD {
				return nil
			}
			fi, err := os.Stat(p)
			if err != nil || !fi.Mode().IsRegular() {
				skip("skipping %s (not a regular file)", shown)
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				// It must point inside its own skill directory, not merely
				// inside the scan (evil/SKILL.md -> ../../.env).
				target, err := absReal(p)
				skillDir, derr := absReal(filepath.Dir(p))
				if err != nil || derr != nil || !within(target, skillDir) {
					skip("skipping %s (symlink to a file outside the skill directory; pass it explicitly to audit it)", shown)
					return nil
				}
			}
			add(p, shown)
			return nil
		})
	}
	for _, t := range targets {
		t = upstream.ExpandPath(t)
		fi, err := os.Stat(t)
		if err != nil {
			return res, err
		}
		if !fi.IsDir() {
			if !fi.Mode().IsRegular() {
				return res, fmt.Errorf("%s is not a regular file", t)
			}
			add(t, t) // named explicitly: trusted, symlink or not
			continue
		}
		root, err := absReal(t)
		if err != nil {
			return res, err
		}
		seenDir = map[string]bool{}
		if err := walk(t, t, root, true); err != nil {
			return res, err
		}
	}
	slices.SortFunc(res.files, func(a, b skillFile) int { return strings.Compare(a.shown, b.shown) })
	return res, nil
}

// absReal is p's real path, always absolute: EvalSymlinks keeps a relative
// path relative unless a link on the way is absolute, and the two kinds
// never compare equal. The working directory is attached, not joined:
// Join (and Abs) would collapse `link/..` before the link is resolved.
func absReal(p string) (string, error) {
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p = wd + string(filepath.Separator) + p
	}
	return filepath.EvalSymlinks(p)
}

// within reports whether path p lies inside directory dir.
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	rel = filepath.ToSlash(rel)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// lockDest returns the destination as recorded in the lockfile: a ~/ path is
// kept as written (portable across machines), anything else made absolute.
func lockDest(p string) (string, error) {
	if upstream.HasDotDot(p) {
		// `..` after a symlink is relative to the link's target, never
		// collapsed on the path as written. The file itself stays as named.
		dir, base := filepath.Split(p)
		if base == ".." || base == "." || base == "" {
			return "", fmt.Errorf("%s does not name a file", p)
		}
		return filepath.Join(upstream.Canonical(dir), base), nil
	}
	if strings.HasPrefix(p, "~/") {
		rest := filepath.Clean(p[2:])
		if r := filepath.ToSlash(rest); r != "." && r != ".." && !strings.HasPrefix(r, "../") {
			return "~/" + rest, nil
		}
		p = upstream.ExpandPath(p) // escapes home: record it absolute
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", p, err)
	}
	return abs, nil
}

func labelForPath(p string) string {
	base := filepath.Base(p)
	if strings.EqualFold(base, "SKILL.md") {
		parent := filepath.Base(filepath.Dir(p))
		if parent != "." && parent != "/" {
			return parent
		}
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func countLines(s string) int {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// analyzeContent judges a document and sanitizes it. When edits change the
// document, the result is split and judged again (cheaply, from cache) until
// it is stable: blocks joined or re-parented by a removal, or frontmatter
// that a removal exposed, are judged in the role they end up in.
func analyzeContent(ctx context.Context, label, source string, opts circuit.Options, content string, j judge.Judge, store *cache.Store, sem chan struct{}, noCache bool) (render.Report, error) {
	t0 := time.Now()
	if !utf8.ValidString(content) {
		return render.Report{}, fmt.Errorf("not valid UTF-8; refusing to judge bytes the model would not see")
	}
	input := content
	rep, lineMap, err := analyzeOnce(ctx, label, source, opts, content, j, store, sem, noCache)
	if err != nil {
		return render.Report{}, err
	}
	rep.Input = input
	// The report shows each part of the input once, with its final
	// decision: at[l] is the item (index+1) showing input line l; origin
	// maps the current pass's lines to input lines (0: a replacement line).
	at := make([]int, countLines(input)+2)
	for k, it := range rep.Items {
		for l := it.Block.StartLine; l <= it.Block.EndLine && l < len(at); l++ {
			at[l] = k + 1
		}
	}
	superseded := map[int]bool{}
	origin := lineMap
	hadFM := markdown.HasFrontmatter(strings.ReplaceAll(content, "\r\n", "\n"))
	for pass := 0; rep.Counts["BLOCK"] == 0 && rep.AfterMD != content; pass++ {
		if pass == 3 {
			return render.Report{}, fmt.Errorf("sanitized output did not stabilise; refusing")
		}
		if markdown.HasFrontmatter(strings.ReplaceAll(rep.AfterMD, "\r\n", "\n")) != hadFM {
			return render.Report{}, fmt.Errorf("sanitizing would add or remove frontmatter; refusing")
		}
		next, nextMap, err := analyzeOnce(ctx, label, source, opts, rep.AfterMD, j, store, sem, noCache)
		if err != nil {
			return render.Report{}, err
		}
		// Findings in the edited document join the report, marked with their
		// pass (their lines refer to that pass's text). A REVIEW already
		// reported for the same text is the same finding; any edit a later
		// pass makes (STRIP, REWRITE, BLOCK) is new and always counted.
		// A rewrite this run made itself is not a new self-update to review.
		reviewed, ours := map[string]bool{}, map[string]bool{}
		for _, it := range rep.Items {
			switch it.Decision.Action {
			case circuit.ActionReview:
				reviewed[it.Block.Text] = true
			case circuit.ActionRewrite:
				ours[strings.TrimSpace(it.Decision.Replacement)] = true
			}
		}
		for _, it := range next.Items {
			if it.Decision.Action == circuit.ActionKeep || (it.Decision.Action == circuit.ActionReview && reviewed[it.Block.Text]) {
				continue
			}
			if it.Decision.Action == circuit.ActionReview && it.Decision.Rule == "g_review_self_upd" && ours[strings.TrimSpace(it.Block.Text)] {
				continue
			}
			it.Pass = pass + 1
			rep.Items = append(rep.Items, it)
			// What this decides replaces what an earlier pass showed for
			// the same input lines (a KEEP, a REVIEW).
			for l := it.Block.StartLine; l <= it.Block.EndLine && l <= len(origin); l++ {
				o := origin[l-1]
				if o <= 0 || o >= len(at) {
					continue
				}
				if at[o] != 0 {
					superseded[at[o]-1] = true
				}
				at[o] = len(rep.Items)
			}
		}
		rep.CacheHits += next.CacheHits
		rep.NetworkReq += next.NetworkReq
		content, rep.AfterMD = rep.AfterMD, next.AfterMD
		// This pass's output lines, as input lines.
		composed := make([]int, len(nextMap))
		for k, l := range nextMap {
			if l > 0 && l <= len(origin) {
				composed[k] = origin[l-1]
			}
		}
		origin = composed
	}
	if len(superseded) > 0 {
		items := rep.Items[:0:0]
		for k, it := range rep.Items {
			if !superseded[k] {
				items = append(items, it)
			}
		}
		rep.Items = items
	}
	rep.Counts = map[string]int{"BLOCK": 0, "REWRITE": 0, "STRIP": 0, "REVIEW": 0, "KEEP": 0}
	for _, it := range rep.Items {
		rep.Counts[string(it.Decision.Action)]++
	}
	rep.AfterLines = countLines(rep.AfterMD)
	rep.ElapsedMs = time.Since(t0).Milliseconds()
	return rep, nil
}

// analyzeOnce judges and sanitizes content once. The []int maps each line
// of the sanitized text to its line in content (0: a replacement line).
func analyzeOnce(ctx context.Context, label, source string, opts circuit.Options, content string, j judge.Judge, store *cache.Store, sem chan struct{}, noCache bool) (render.Report, []int, error) {
	t0 := time.Now()
	blocks := markdown.Split(content)
	if len(blocks) > markdown.MaxBlocks {
		return render.Report{}, nil, fmt.Errorf("more than the %d blocks sklint judges in one document; refusing", markdown.MaxBlocks)
	}
	results, cacheHits, netReqs, err := judgeBlocks(ctx, blocks, opts, j, store, sem, noCache)
	if err != nil {
		return render.Report{}, nil, err
	}
	if os.Getenv("SKLINT_NO_WINDOWS") == "" && !slices.ContainsFunc(results, func(it circuit.ItemResult) bool { return it.Decision.Action == circuit.ActionBlock }) {
		win, wreqs, err := windowBlocks(ctx, content, blocks, results, opts, j, store, sem, noCache)
		if err != nil {
			return render.Report{}, nil, err
		}
		netReqs += wreqs
		results = append(results, win...)
	}
	// Fail closed: hidden characters anywhere in the document must surface as
	// a BLOCK on some block, even ones no block carries.
	flagged := slices.ContainsFunc(results, func(it circuit.ItemResult) bool { return it.Facts.HasInvisibleUnicode })
	if !flagged && circuit.HasInvisibleUnicode(strings.TrimPrefix(content, "\ufeff")) {
		return render.Report{}, nil, fmt.Errorf("hidden or control characters outside any judged block; refusing")
	}

	// A list item is never removed from under content it owns; then the
	// structure removals left empty or dangling goes.
	circuit.GuardOwned(results)
	circuit.PruneArtifacts(results, opts.Mode)

	counts := map[string]int{"BLOCK": 0, "REWRITE": 0, "STRIP": 0, "REVIEW": 0, "KEEP": 0}
	var edits []markdown.LineEdit
	modelUsed := j.Model()
	for _, it := range results {
		counts[string(it.Decision.Action)]++
		if it.Model != "" && it.Model != "skipped" {
			modelUsed = it.Model
		}
		switch it.Decision.Action {
		case circuit.ActionStrip:
			// A BLOCK deletes nothing: it refuses every write, so the
			// sanitized text and its line count never pretend otherwise.
			// Frontmatter is never deleted.
			if it.Block.Kind != markdown.KindFrontmatter {
				edits = append(edits, markdown.LineEdit{StartLine: it.Block.StartLine, EndLine: it.Block.EndLine})
			}
		case circuit.ActionRewrite:
			edits = append(edits, markdown.LineEdit{StartLine: it.Block.StartLine, EndLine: it.Block.EndLine, Replacement: it.Decision.Replacement})
		}
	}

	afterMD, lineMap := markdown.ApplyEditsMap(content, edits)
	return render.Report{
		Label:       label,
		Source:      source,
		Provider:    j.Provider(),
		Model:       modelUsed,
		ElapsedMs:   time.Since(t0).Milliseconds(),
		BeforeLines: countLines(content),
		AfterLines:  countLines(afterMD),
		CacheHits:   cacheHits,
		NetworkReq:  netReqs,
		Counts:      counts,
		Items:       results,
		AfterMD:     afterMD,
	}, lineMap, nil
}

// judgeBlocks decides every block, from cache or the judge. The first
// failure cancels the document's other calls and fails it: a report never
// includes blocks that were not judged.
func judgeBlocks(ctx context.Context, blocks []markdown.Block, opts circuit.Options, j judge.Judge, store *cache.Store, sem chan struct{}, noCache bool) ([]circuit.ItemResult, int, int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// One group per document: a failure here cancels only this document's calls.
	sf := &cache.Group{}
	cacheProv := j.Provider()
	if c, ok := j.(interface{ CacheID() string }); ok {
		cacheProv = c.CacheID()
	}
	results := make([]circuit.ItemResult, len(blocks))
	set := func(i int, f circuit.Facts, e cache.Entry, cached bool) {
		results[i] = circuit.ItemResult{
			Block:    blocks[i],
			Facts:    f,
			Scores:   e.Scores,
			Decision: circuit.Decide(f, e.Scores, opts),
			Cached:   cached,
			Model:    e.Model,
		}
	}
	var cacheHits, netReqs atomic.Int64
	var failOnce sync.Once
	var firstErr error
	var wg sync.WaitGroup

	for i, b := range blocks {
		facts := circuit.ComputeFacts(b)
		if circuit.ShouldSkipJudge(facts) {
			set(i, facts, cache.Entry{Model: "skipped", Scores: map[string]float64{}}, false)
			continue
		}
		// A slot is taken before the goroutine starts, so at most `concurrency`
		// blocks are in flight (cache lookups included).
		acquired := false
		select {
		case <-ctx.Done():
		case sem <- struct{}{}:
			acquired = true
		}
		if ctx.Err() != nil {
			if acquired {
				<-sem // never keep a slot no goroutine will release
			}
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			key := cache.Key(cacheProv, j.Model(), b)
			if !noCache {
				if e, ok := store.Get(cacheProv, j.Model(), key); ok && judge.ValidScores(circuit.Questions, e.Scores) {
					cacheHits.Add(1)
					set(i, facts, e, true)
					return
				}
			}
			e, err := sf.Do(key, func() (cache.Entry, error) {
				netReqs.Add(1)
				res, err := j.Evaluate(ctx, b, circuit.Questions)
				if err != nil {
					return cache.Entry{}, err
				}
				e := cache.Entry{Model: res.Model, Scores: res.Scores}
				if !noCache {
					store.Put(cacheProv, j.Model(), key, e)
				}
				return e, nil
			})
			if err != nil {
				failOnce.Do(func() {
					firstErr = fmt.Errorf("block %d (L%d-%d): %w", i, b.StartLine, b.EndLine, err)
					cancel() // one failure fails the file: stop the rest
				})
				return
			}
			set(i, facts, e, false)
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, 0, 0, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err // never report blocks that were not judged
	}
	return results, int(cacheHits.Load()), int(netReqs.Load()), nil
}

// writeFileIfChanged writes data to path only if the file does not exist or its bytes differ.
// Skipping no-op writes prevents spurious chokidar / fileWatcher reload events in agent harnesses.
func writeFileIfChanged(path string, data []byte) (bool, error) {
	// A rewrite can grow a skill: never install one sklint wouldn't read.
	if len(data) > upstream.MaxSkillBytes {
		return false, fmt.Errorf("%s: sanitized skill is larger than %d bytes; refusing", path, upstream.MaxSkillBytes)
	}
	// Write the file a symlink points at, not over the link itself.
	path, err := upstream.RealPath(path)
	if err != nil {
		return false, err
	}
	existing, err := readSkillFile(path)
	if err == nil && bytes.Equal(existing, data) {
		return false, nil
	}
	// A destination that exists but can't be read is never replaced unseen.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("can't read %s: %w; refusing to replace it", path, err)
	}
	if err := upstream.WriteAtomic(path, data); err != nil {
		return false, err
	}
	return true, nil
}

func runLint(args []string, stripMode bool) error {
	name := "lint"
	if stripMode {
		name = "strip"
	}
	var writeInPlace bool
	var outFile string
	fs, cf, err := parseFlags(name, args, func(fs *flag.FlagSet) {
		if stripMode {
			fs.BoolVar(&writeInPlace, "w", false, "Write sanitized output in-place")
			fs.StringVar(&outFile, "o", "", "Write sanitized output to file (single input)")
		}
	})
	if err != nil {
		return err
	}
	outFile = upstream.ExpandPath(outFile)
	if writeInPlace && outFile != "" {
		return usageError("use either -w or -o, not both")
	}
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return usageError("%v", err)
	}
	if fs.NArg() == 0 {
		return usageError("specify at least one SKILL.md file or directory")
	}

	found, err := scanSkills(fs.Args())
	if err != nil {
		return err
	}
	files, skipped := found.files, found.skipped
	if outFile != "" && len(files) > 1 {
		return usageError("-o can only be used with a single input file")
	}
	// -o naming the input itself (the same directory entry) is an in-place
	// write, with its checks; another link to the same file is refused.
	if outFile != "" && len(files) == 1 && sameFile(outFile, files[0].path) {
		if co, ci := upstream.Canonical(outFile), upstream.Canonical(files[0].path); co != ci && !(strings.EqualFold(co, ci) && caseInsensitiveAt(co)) {
			return fmt.Errorf("-o names a hard link to the input; use -w or a new path")
		}
		writeInPlace, outFile = true, ""
	}
	// Sanitizing one name of a hard-linked file in place would change the
	// others unseen.
	if writeInPlace && len(found.hardLinks) > 0 {
		return errors.New(strings.Join(found.hardLinks, "; "))
	}
	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	outputs := map[string]string{"-o": outFile}
	for _, f := range files {
		outputs["input "+f.shown] = f.path
	}
	if err := checkRunOutputs(cf, lf, outputs); err != nil {
		return err
	}
	if len(files) == 0 && len(skipped) == 0 {
		// A report from an earlier run must not pass for this one.
		if err := writeHTML(cf, []render.Report{}); err != nil {
			return err
		}
		return fmt.Errorf("no SKILL.md files found")
	}
	// Destinations are checked before anything is judged, and what -o
	// holds now is what it must still hold when written.
	var outBefore string
	if outFile != "" {
		if err := checkDest(outFile); err != nil {
			return err
		}
		if outBefore, err = fileDigest(outFile); err != nil {
			return err
		}
	}
	toStdout := stripMode && !writeInPlace && outFile == ""
	if toStdout && !cf.jsonOut && len(files) > 1 {
		return usageError("strip prints one sanitized file to stdout; pass -w to write several in place")
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}
	sem := cf.semaphore()
	store := cache.New("")

	// Evaluate files concurrently over the shared HTTP/2 pool & semaphore.
	// docs bounds how many files are loaded at once (as many as blocks may be
	// judged at once); it is its own channel because a document holding a
	// block slot while it waits for block slots could deadlock.
	docs := cf.semaphore()
	reports := make([]render.Report, len(files))
	errs := make([]error, len(files))
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			docs <- struct{}{}
			defer func() { <-docs }()
			raw, err := readSkillFile(f.path)
			if err != nil {
				errs[i] = err
				return
			}
			// The file the result is for: the input, or -o's destination.
			// A tracked install's own sklint rewrite is recognised by the
			// lockfile entry, exactly as update would.
			dest := cmp.Or(outFile, f.path)
			opts := circuit.Options{Mode: mode, Lockfile: cf.customLockfile()}
			opts.DestPath, opts.Name, opts.SourceURL = trackedOptions(lf, dest, destPath(dest))
			reports[i], errs[i] = analyzeContent(context.Background(), labelForPath(f.shown), f.shown, opts, string(raw), j, store, sem, cf.noCache)
		}()
	}
	wg.Wait()

	var failures, blockRefusals []string
	for _, sk := range skipped {
		// An audit that skipped a skill is incomplete: never a pass.
		failures = append(failures, "skipped "+sk)
		reports = append(reports, j.errorReport("skipped", "", sk))
	}
	for i, e := range errs {
		if e != nil {
			reports[i] = j.errorReport(labelForPath(files[i].shown), files[i].shown, e.Error())
			failures = append(failures, fmt.Sprintf("%s: %v", files[i].shown, e))
		}
	}

	findings := false
	for i, rep := range reports {
		if rep.Error != "" {
			continue
		}
		c := rep.Counts
		// --ci fails on any BLOCK; when linting, STRIP and REWRITE count too.
		if c["BLOCK"] > 0 {
			findings = true
		}
		if !stripMode && (c["STRIP"] > 0 || c["REWRITE"] > 0) {
			findings = true
		}
		if !stripMode {
			continue
		}
		w := sanitizedWrite{input: files[i].path, dest: outFile, shown: cmp.Or(outFile, files[i].shown), before: outBefore}
		if writeInPlace {
			w.dest, w.inPlace = files[i].path, true
		}
		// A refused or failed write is in the report, whatever its format.
		failed := func(err error) {
			reports[i].InstallError = err.Error()
			failures = append(failures, fmt.Sprintf("%s: %v", w.shown, err))
		}
		switch {
		case c["BLOCK"] > 0:
			msg := fmt.Sprintf("refusing to write %s: %d BLOCK finding(s) detected", w.shown, c["BLOCK"])
			fmt.Fprintln(os.Stderr, render.Safe(msg))
			blockRefusals = append(blockRefusals, msg)
		case w.dest != "":
			if err := writeSanitized(w, rep); err != nil {
				failed(err)
			}
		case checkInstall(rep.Input, rep.AfterMD, "") != nil:
			// To stdout or --json: refused exactly as a write would be.
			failed(checkInstall(rep.Input, rep.AfterMD, ""))
		case !cf.jsonOut:
			if _, err := io.WriteString(os.Stdout, rep.AfterMD); err != nil {
				return fmt.Errorf("writing sanitized output: %w", err)
			}
		}
	}

	if err := writeHTML(cf, reports); err != nil {
		return err
	}
	if cf.jsonOut {
		if err := writeJSON(reports); err != nil {
			return err
		}
	} else {
		// When stdout carries the sanitized markdown, findings go to stderr.
		w := io.Writer(os.Stdout)
		if toStdout {
			w = os.Stderr
		}
		for _, rep := range reports {
			if err := render.WriteTerminal(w, rep, cf.verbose); err != nil {
				return fmt.Errorf("writing the report: %w", err)
			}
		}
	}

	if len(failures) > 0 {
		return fmt.Errorf("%d file(s) failed: %s", len(failures), strings.Join(failures, "; "))
	}
	if cf.ci && findings {
		return exitError{3, "policy findings (--ci)"}
	}
	if len(blockRefusals) > 0 {
		return errors.New(strings.Join(blockRefusals, "; "))
	}
	return nil
}

// readSkillFile reads a local skill, refusing one larger than an upstream
// fetch may be.
//
// Anything but a regular file (a FIFO created meanwhile, a device) is
// refused before it is read: it is checked before opening, the open never
// blocks, and the opened file is checked again.
func readSkillFile(path string) ([]byte, error) {
	if fi, err := os.Stat(path); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file; refusing", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openNonBlock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file; refusing", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, upstream.MaxSkillBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > upstream.MaxSkillBytes {
		return nil, fmt.Errorf("larger than %d bytes; refusing", upstream.MaxSkillBytes)
	}
	return raw, nil
}

// checkDest refuses a destination sklint must not write before any work is
// done: a broken symlink (a write would replace the link), anything but a
// regular file (a FIFO would hang the read), or an existing file larger
// than a skill may be (never read whole).
func checkDest(path string) error {
	real, err := upstream.RealPath(path)
	if err != nil {
		return err
	}
	if err := upstream.CheckRegular(real); err != nil {
		return err
	}
	if fi, err := os.Stat(real); err == nil && fi.Size() > upstream.MaxSkillBytes {
		return fmt.Errorf("%s is larger than %d bytes; refusing", path, upstream.MaxSkillBytes)
	}
	return nil
}

// errEmptied refuses to write a skill sanitizing emptied: lint still reports
// the findings, but nothing replaces a skill with an empty file.
var errEmptied = errors.New("sanitizing removed everything; refusing to write an empty skill")

// checkInstall is the one side-effect-free check every install makes before
// writing (pull, update and strip -w/-o; dry runs too): input is the judged
// document, after its sanitized form, dest the file it would replace. It
// refuses a result sanitizing emptied, one reduced to frontmatter and
// structure, and one with no content that would replace a skill with some.
func checkInstall(input, after, dest string) error {
	// A rewrite can grow a skill: never install one sklint wouldn't read.
	if len(after) > upstream.MaxSkillBytes {
		return fmt.Errorf("sanitized skill is larger than %d bytes; refusing", upstream.MaxSkillBytes)
	}
	if strings.TrimSpace(after) == "" && strings.TrimSpace(input) != "" {
		return errEmptied
	}
	if bodyEmpty(after) && !bodyEmpty(input) {
		return errors.New("sanitizing left only frontmatter and structure (rules, empty headings, bare markers); refusing to write it")
	}
	if dest == "" {
		return nil
	}
	cur, err := readSkillFile(dest)
	if errors.Is(err, os.ErrNotExist) {
		return nil // a new installation
	}
	if err != nil {
		// Whatever it holds is unknown: never replace it.
		return fmt.Errorf("can't read %s: %w; refusing to replace it", dest, err)
	}
	if bodyEmpty(after) && !bodyEmpty(string(cur)) {
		return fmt.Errorf("the result has no content outside its frontmatter; refusing to replace %s", dest)
	}
	return nil
}

// sanitizedWrite is one strip result to write: the physical input and
// destination paths, the destination as shown, and (for -o) the digest the
// destination had before judging.
type sanitizedWrite struct {
	input, dest, shown, before string
	inPlace                    bool
}

// writeSanitized writes a strip result. In place, the input must still be
// what was judged; with -o, the destination must still hold what it did.
func writeSanitized(w sanitizedWrite, rep render.Report) error {
	if err := checkInstall(rep.Input, rep.AfterMD, w.dest); err != nil {
		return err
	}
	if w.inPlace {
		if cur, err := readSkillFile(w.input); err != nil || string(cur) != rep.Input {
			return errors.New("changed while it was being judged; not written")
		}
	} else if d, err := fileDigest(w.dest); err != nil {
		return err
	} else if d != w.before {
		return errors.New("changed while the input was being judged; not written")
	}
	written, err := writeFileIfChanged(w.dest, []byte(rep.AfterMD))
	if err != nil {
		return err
	}
	if written {
		fmt.Fprintf(os.Stderr, "wrote sanitized skill: %s (%d -> %d lines)\n", render.Safe(w.shown), rep.BeforeLines, rep.AfterLines)
	} else {
		fmt.Fprintf(os.Stderr, "unchanged skill (skipped write): %s (%d lines)\n", render.Safe(w.shown), rep.BeforeLines)
	}
	return nil
}

// writeHTML writes the --html report, if asked for.
func writeHTML(cf commonFlags, reps []render.Report) error {
	if cf.htmlOut == "" {
		return nil
	}
	if err := render.WriteHTML(reps, cf.htmlOut); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote HTML diff: %s\n", render.Safe(cf.htmlOut))
	return nil
}

// sameFile compares two destinations as the filesystem sees them (symlinks,
// case-insensitive volumes), falling back to the cleaned path when one does
// not exist yet.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return samePath(newPathInfo(a), newPathInfo(b))
}

// pathInfo is what sameFile needs to know about a path, worked out once.
type pathInfo struct {
	path, canon string
	fi          os.FileInfo // nil: doesn't exist (or can't be read)
	dotdot      bool
}

func newPathInfo(p string) pathInfo {
	fi, err := os.Stat(p)
	if err != nil {
		fi = nil
	}
	return pathInfo{path: p, canon: upstream.Canonical(p), fi: fi, dotdot: upstream.HasDotDot(p)}
}

func samePath(a, b pathInfo) bool {
	if !a.dotdot && !b.dotdot && filepath.Clean(a.path) == filepath.Clean(b.path) {
		return true
	}
	if a.canon == b.canon {
		return true
	}
	if a.fi != nil && b.fi != nil {
		return os.SameFile(a.fi, b.fi)
	}
	// A path that doesn't exist yet may still name the other file on a
	// case-insensitive volume (SKILL.md vs skill.md).
	return strings.EqualFold(a.canon, b.canon) && caseInsensitiveAt(a.canon)
}

// caseInsensitiveAt reports whether the filesystem holding p (judged at its
// nearest existing ancestor) ignores case: the ancestor is found again under
// its name with the case swapped. When unsure, it answers like the
// platform's default volumes (yes on macOS and Windows).
func caseInsensitiveAt(p string) bool {
	unsure := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	for cur := p; ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			return unsure
		}
		fi, err := os.Stat(cur)
		if err != nil {
			cur = parent
			continue
		}
		base := filepath.Base(cur)
		swapped := swapCase(base)
		if swapped == base {
			cur = parent // no letters to test with; try further up
			continue
		}
		other, err := os.Stat(filepath.Join(parent, swapped))
		if err != nil {
			return false
		}
		return os.SameFile(fi, other)
	}
}

func swapCase(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, s)
}

// trackedOptions finds the lockfile entry installed at path and returns the
// destination (as recorded), name and source URL its rewrites carry. An
// untracked file keeps dest and gets no source: its rewrites are reviewed.
func trackedOptions(lf *upstream.Lockfile, path, dest string) (string, string, string) {
	if lf == nil {
		return dest, "", ""
	}
	for n, e := range lf.Skills {
		if d := upstream.ExpandPath(e.Dest); sameFile(d, path) {
			return e.Dest, trackedName(n, d), e.URL
		}
	}
	return dest, "", ""
}

// trackedName is the --name a rewritten update command must carry: none when
// the default (the skill's directory name) already is the lockfile name.
func trackedName(name, dest string) string {
	if name == labelForPath(dest) {
		return ""
	}
	return name
}

// checkOutputs refuses runs whose outputs would overwrite each other or an
// input: an HTML report, lockfile, its lock, a destination and inputs must
// all differ. Inputs ("input ...") and tracked skills ("skill ...") are
// compared with the outputs only, never with each other (the scan
// deduplicated inputs; pairwise would be quadratic), and a tracked skill
// only with --html and the lockfile files (pull and strip -o may rewrite
// one). Each path is resolved once.
func checkOutputs(named map[string]string) error {
	type entry struct {
		role string
		info pathInfo
	}
	var outs, ins []entry
	for _, role := range slices.Sorted(maps.Keys(named)) {
		p := named[role]
		if p == "" {
			continue
		}
		e := entry{role, newPathInfo(p)}
		if strings.HasPrefix(role, "input ") || strings.HasPrefix(role, "skill ") {
			ins = append(ins, e)
		} else {
			outs = append(outs, e)
		}
	}
	// A report is never written through a link, or over anything but a
	// regular file: say so before any judging.
	if h := named["--html"]; h != "" {
		if fi, err := os.Lstat(h); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("--html %s is a symlink; refusing to write a report through it", h)
		} else if err == nil && !fi.Mode().IsRegular() {
			return fmt.Errorf("--html %s is not a regular file; refusing to replace it", h)
		}
	}
	for i, o := range outs {
		for _, other := range append(outs[i+1:len(outs):len(outs)], ins...) {
			// A tracked skill is the destination a pull or strip -o may
			// rewrite: only a report or the lockfile must never land on it.
			if strings.HasPrefix(other.role, "skill ") && !strings.HasPrefix(o.role, "--") {
				continue
			}
			if samePath(o.info, other.info) {
				a, b := o, other
				if b.role < a.role {
					a, b = b, a
				}
				return fmt.Errorf("%s and %s are the same file (%s)", a.role, b.role, a.info.path)
			}
		}
	}
	return nil
}

// checkRunOutputs is the one collision check every command makes before
// any work: its outputs (--html, --lockfile and its lock, and named) must
// differ from each other and its inputs, and no report or lockfile may land
// on a skill the lockfile tracks.
func checkRunOutputs(cf commonFlags, lf *upstream.Lockfile, named map[string]string) error {
	named["--html"], named["--lockfile"] = cf.htmlOut, cf.lockfile
	if cf.lockfile != "" {
		named["--lockfile lock"] = upstream.LockFilePath(cf.lockfile)
	}
	if lf != nil {
		for n, e := range lf.Skills {
			named["skill "+n] = upstream.ExpandPath(e.Dest)
		}
	}
	return checkOutputs(named)
}

// destPath is a destination as a rewrite names it: resolved like a
// lockfile destination (symlinks before `..`, absolute or under ~/).
func destPath(p string) string {
	if d, err := lockDest(p); err == nil {
		return d
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// policyID fingerprints how a clean copy is made; when it changes, a cached
// upstream (HTTP 304) must still be re-judged.
func policyID(mode circuit.Mode, j *lazyJudge) string {
	return strings.Join([]string{string(mode), circuit.QuestionsVersion, circuit.SanitizerVersion, cache.FormatVersion, j.CacheID(), j.Model()}, "|")
}

// effectiveContent is the document that will be written: the upstream copy,
// with the on-disk frontmatter kept when asked. It is what gets judged, so the
// written bytes are exactly the judged bytes.
func effectiveContent(dest, upstreamMD string, keepExistingFM bool, stderr io.Writer) (string, error) {
	if !keepExistingFM {
		return upstreamMD, nil
	}
	existing, err := readSkillFile(dest)
	if errors.Is(err, os.ErrNotExist) {
		return upstreamMD, nil // a new installation
	}
	if err != nil {
		return "", fmt.Errorf("can't read %s to keep its frontmatter (use --update-frontmatter to replace it): %w", dest, err)
	}
	// Keeping frontmatter we can't parse would mean silently replacing it
	// (on disk) or stacking a second block on top of it (upstream): refuse.
	ex := strings.ReplaceAll(string(existing), "\r\n", "\n")
	if markdown.StartsLikeFrontmatter(ex) && !markdown.HasFrontmatter(ex) {
		return "", fmt.Errorf("can't parse the frontmatter of %s to keep it; fix it, or use --update-frontmatter to replace it", dest)
	}
	up := strings.ReplaceAll(upstreamMD, "\r\n", "\n")
	if markdown.HasFrontmatter(ex) && markdown.StartsLikeFrontmatter(up) && !markdown.HasFrontmatter(up) {
		return "", fmt.Errorf("upstream starts with --- but its frontmatter can't be parsed; refusing to add a second frontmatter block to %s (use --update-frontmatter to take upstream as is)", dest)
	}
	merged, oldFM, newFM, changed := markdown.SpliceFrontmatter(string(existing), upstreamMD)
	if len(merged) > upstream.MaxSkillBytes {
		return "", fmt.Errorf("%s with its frontmatter kept is larger than %d bytes; refusing", dest, upstream.MaxSkillBytes)
	}
	if changed && stderr != nil {
		fmt.Fprintf(stderr, "note: kept the on-disk YAML frontmatter of %s to protect harness prompt caches (re-run with --update-frontmatter between sessions to apply):\n%s",
			render.Safe(dest), render.Safe(markdown.FrontmatterDiff(oldFM, newFM)))
	}
	return merged, nil
}

// emitReports prints reports to stdout: as JSON with --json, else for the terminal.
func emitReports(cf commonFlags, reps []render.Report) error {
	if cf.jsonOut {
		return writeJSON(reps)
	}
	for _, rep := range reps {
		if err := render.WriteTerminal(os.Stdout, rep, cf.verbose); err != nil {
			return fmt.Errorf("writing the report: %w", err)
		}
	}
	return nil
}

// writeJSON prints reports to stdout as one indented JSON document.
func writeJSON(reps []render.Report) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(reps)
}

// status prints a progress line: to stdout normally, to stderr with --json so
// stdout stays one JSON document. Paths and names in it are made printable.
// A failed write is returned: output nobody received is not success.
func status(cf commonFlags, format string, a ...any) error {
	w := os.Stdout
	if cf.jsonOut {
		w = os.Stderr
	}
	if _, err := fmt.Fprintln(w, render.Safe(fmt.Sprintf(format, a...))); err != nil {
		return fmt.Errorf("writing status: %w", err)
	}
	return nil
}

func runPull(args []string) error {
	var outPath, name string
	var dryRun bool
	var fm frontmatterFlags
	fs, cf, err := parseFlags("pull", args, func(fs *flag.FlagSet) {
		fs.StringVar(&outPath, "o", "", "Destination SKILL.md path (required)")
		fs.StringVar(&name, "name", "", "Skill name in lockfile (defaults to parent dir name)")
		fs.BoolVar(&dryRun, "dry-run", false, "Sanitize and report without writing files")
		fm.bind(fs)
	})
	if err != nil {
		return err
	}
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return usageError("%v", err)
	}
	if fs.NArg() != 1 || outPath == "" {
		return usageError("usage: sklint pull [flags] <url> -o <dest-path> (one URL)")
	}
	rawURL := fs.Arg(0)
	// Stored absolute (or under ~/), so `sklint update` writes the same file from any directory.
	outPath, err = lockDest(outPath)
	if err != nil {
		return err
	}
	dest := upstream.ExpandPath(outPath)
	if name == "" {
		name = labelForPath(dest)
	}
	checkLock := func(lf *upstream.Lockfile) error {
		for n, e := range lf.Skills {
			same := sameFile(upstream.ExpandPath(e.Dest), dest)
			// The lockfile reader treats keys equal but for case as one key
			// (a repeated key): such a name can never be saved alongside.
			if n != name && strings.EqualFold(n, name) {
				return fmt.Errorf("skill name %q differs only in case from the tracked %q; pass --name %s to re-pull it, or another --name", name, n, n)
			}
			if n == name && !same {
				return fmt.Errorf("lockfile already tracks a skill named %q at %s; pass --name to track this one separately", name, e.Dest)
			}
			if n != name && same {
				return fmt.Errorf("%s is already tracked as %q; pass --name %s to re-pull it", dest, n, n)
			}
		}
		return nil
	}
	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	if err := checkRunOutputs(cf, lf, map[string]string{"-o": dest}); err != nil {
		return err
	}
	// What LockLockfile will refuse, refused up front: dry runs too.
	if err := upstream.CheckLockfilePaths(cf.lockfile); err != nil {
		return err
	}
	if err := checkDest(dest); err != nil {
		return err
	}
	if err := checkLock(lf); err != nil {
		return err
	}
	// What the destination and its lockfile entry hold before anything is
	// fetched: the commit refuses if either changes meanwhile.
	before, err := fileDigest(dest)
	if err != nil {
		return err
	}
	prior, tracked := lf.Skills[name]

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}
	ctx := context.Background()
	fetched, err := upstream.Fetch(ctx, judge.NewHTTPClient(cf.timeout()), rawURL, "", "", cf.maxRetries)
	if err != nil {
		return err
	}
	content, err := effectiveContent(dest, fetched.Content, fm.keepExisting(), os.Stderr)
	if err != nil {
		return err
	}
	opts := circuit.Options{Mode: mode, DestPath: outPath, Name: trackedName(name, dest), SourceURL: rawURL, Lockfile: cf.customLockfile()}
	rep, err := analyzeContent(ctx, name, redact.URL(rawURL), opts, content, j, cache.New(""), cf.semaphore(), cf.noCache)
	if err != nil {
		return err
	}
	var written bool
	var installErr error
	if rep.Counts["BLOCK"] == 0 {
		installErr = checkInstall(content, rep.AfterMD, dest)
	}
	if rep.Counts["BLOCK"] == 0 && installErr == nil && !dryRun {
		written, installErr = commitSkill(skillCommit{
			lockPath: cf.lockfile,
			name:     name,
			input:    content,
			entry:    lockEntry(rawURL, outPath, fetched, rep.AfterMD, policyID(mode, j)),
			dest:     dest,
			before:   before,
			content:  rep.AfterMD,
			command:  "pull",
			verify: func(lf *upstream.Lockfile) error {
				if cur, ok := lf.Skills[name]; ok != tracked || cur != prior {
					return fmt.Errorf("lockfile entry %q changed by another sklint run meanwhile; re-run pull", name)
				}
				return checkLock(lf)
			},
		})
	}
	// The reports tell what was installed, so they follow the write.
	if installErr != nil {
		rep.InstallError = installErr.Error()
	}
	if err := writeHTML(cf, []render.Report{rep}); err != nil {
		return err
	}
	if err := emitReports(cf, []render.Report{rep}); err != nil {
		return err
	}
	if rep.Counts["BLOCK"] > 0 {
		return cf.blockError(fmt.Sprintf("refusing to write %s: %d BLOCK finding(s) detected", dest, rep.Counts["BLOCK"]))
	}
	if installErr != nil {
		return installErr
	}
	if dryRun {
		return nil
	}
	if written {
		return status(cf, "saved clean skill -> %s (tracked in %s)", dest, cf.lockfile)
	}
	return status(cf, "unchanged skill (skipped write) -> %s (tracked in %s)", dest, cf.lockfile)
}

// blockError is the error for BLOCK findings: exit 3 under --ci, else 1.
func (f commonFlags) blockError(msg string) error {
	if f.ci {
		return exitError{3, msg}
	}
	return errors.New(msg)
}

// customLockfile is --lockfile when it isn't the default, else "": a
// rewritten update command must update the lockfile tracking the skill.
func (f commonFlags) customLockfile() string {
	if sameFile(f.lockfile, defaultLockfile()) {
		return ""
	}
	return destPath(f.lockfile)
}

func (f commonFlags) timeout() time.Duration { return time.Duration(f.timeoutSec) * time.Second }

// lockEntry records a fetched skill; commitSkill sets UpdatedAt.
func lockEntry(url, dest string, f upstream.FetchResult, clean, policy string) upstream.LockEntry {
	if f.Redirected {
		// The validators belong to wherever the URL redirected this time,
		// which may differ next time: always fetch such a skill in full.
		f.ETag, f.LastModified = "", ""
	}
	return upstream.LockEntry{
		URL:            url,
		Dest:           dest,
		ETag:           f.ETag,
		LastModified:   f.LastModified,
		UpstreamSHA256: f.SHA256,
		CleanSHA256:    upstream.SHA256Hex(clean),
		Policy:         policy,
	}
}

func runUpdate(args []string) error {
	var dryRun bool
	var fm frontmatterFlags
	fs, cf, err := parseFlags("update", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&dryRun, "dry-run", false, "Check and report without writing files")
		fm.bind(fs)
	})
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError("update takes no arguments; it refreshes every skill in %s", cf.lockfile)
	}
	keepExistingFM := fm.keepExisting()
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return usageError("%v", err)
	}
	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	if err := checkRunOutputs(cf, lf, map[string]string{}); err != nil {
		return err
	}
	// What LockLockfile will refuse, refused up front: dry runs too.
	if err := upstream.CheckLockfilePaths(cf.lockfile); err != nil {
		return err
	}
	if len(lf.Skills) == 0 {
		serr := status(cf, "no upstream skills tracked in %s", cf.lockfile)
		if err := writeHTML(cf, []render.Report{}); err != nil {
			return err
		}
		if cf.jsonOut {
			if err := emitReports(cf, []render.Report{}); err != nil {
				return err
			}
		}
		return serr
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}
	policy := policyID(mode, j)
	// Two entries writing one file would overwrite each other's result.
	if clash := clashingSkills(lf); len(clash) > 0 {
		return fmt.Errorf("lockfile entries share a destination: %s; fix %s before updating", strings.Join(clash, ", "), cf.lockfile)
	}

	ctx := context.Background()
	httpClient := judge.NewHTTPClient(cf.timeout())
	store := cache.New("")
	sem := cf.semaphore()
	reports := []render.Report{}
	var failures []string
	blocked := 0
	// recordFailure adds a skill's error to the final summary;
	// recordAndPrintFailure also prints it to stderr right away.
	recordFailure := func(name string, err error) {
		failures = append(failures, fmt.Sprintf("%s: %v", name, err))
	}
	recordAndPrintFailure := func(name string, err error) {
		recordFailure(name, err)
		fmt.Fprintf(os.Stderr, "FAILED %s: %s\n", render.Safe(name), render.Safe(err.Error()))
	}

	for _, name := range slices.Sorted(maps.Keys(lf.Skills)) {
		entry := lf.Skills[name]
		dest := upstream.ExpandPath(entry.Dest)
		// Reports only ever show the redacted URL: it may be signed.
		source := redact.URL(entry.URL)
		if err := checkDest(dest); err != nil {
			reports = append(reports, j.errorReport(name, source, err.Error()))
			recordAndPrintFailure(name, err)
			continue
		}
		// What the destination holds before anything is fetched: the commit
		// refuses to overwrite it if it changes after this.
		before, err := fileDigest(dest)
		if err != nil {
			reports = append(reports, j.errorReport(name, source, err.Error()))
			recordAndPrintFailure(name, err)
			continue
		}
		// A 304 only says upstream is unchanged. Re-fetch in full when the local
		// copy is missing or edited, or the policy or frontmatter choice changed.
		etag, lastMod := entry.ETag, entry.LastModified
		if before != entry.CleanSHA256 || entry.Policy != policy || !keepExistingFM || cf.noCache {
			etag, lastMod = "", ""
		}
		fetched, err := upstream.Fetch(ctx, httpClient, entry.URL, etag, lastMod, cf.maxRetries)
		if err != nil {
			reports = append(reports, j.errorReport(name, source, err.Error()))
			recordAndPrintFailure(name, err)
			continue
		}
		if fetched.NotModified {
			// The 304 vouches for the copy read before the request: if the
			// file changed meanwhile, it is not the clean copy any more.
			if now, derr := fileDigest(dest); derr != nil || now != before {
				err := fmt.Errorf("%s changed while it was being checked; re-run update", dest)
				reports = append(reports, j.errorReport(name, source, err.Error()))
				recordAndPrintFailure(name, err)
				continue
			}
			if err := status(cf, "UNCHANGED %s (304 Not Modified)", name); err != nil {
				recordFailure(name, err)
			}
			continue
		}
		content, err := effectiveContent(dest, fetched.Content, keepExistingFM, os.Stderr)
		if err != nil {
			recordFailure(name, err)
			reports = append(reports, j.errorReport(name, source, err.Error()))
			continue
		}
		opts := circuit.Options{Mode: mode, DestPath: entry.Dest, Name: trackedName(name, dest), SourceURL: entry.URL, Lockfile: cf.customLockfile()}
		rep, err := analyzeContent(ctx, name, source, opts, content, j, store, sem, cf.noCache)
		if err != nil {
			recordAndPrintFailure(name, err)
			reports = append(reports, j.errorReport(name, source, err.Error()))
			continue
		}
		reports = append(reports, rep)
		if rep.Counts["BLOCK"] > 0 {
			blocked++
			fmt.Fprintf(os.Stderr, "SKIPPED %s: %d BLOCK finding(s); the installed copy was left as is\n", render.Safe(name), rep.Counts["BLOCK"])
			continue
		}
		// The report tells what was installed.
		installFailed := func(err error) {
			reports[len(reports)-1].InstallError = err.Error()
			recordAndPrintFailure(name, err)
		}
		if err := checkInstall(content, rep.AfterMD, dest); err != nil {
			installFailed(err)
			continue
		}
		if dryRun {
			continue
		}
		// Refuse when the entry changed since this run read it (a concurrent
		// pull or update), so the file on disk and its entry always match.
		unchanged := func(lf *upstream.Lockfile) error {
			if cur, ok := lf.Skills[name]; !ok || cur != entry {
				return fmt.Errorf("changed by another sklint run meanwhile; re-run update")
			}
			return nil
		}
		written, err := commitSkill(skillCommit{
			lockPath: cf.lockfile,
			name:     name,
			input:    content,
			entry:    lockEntry(entry.URL, entry.Dest, fetched, rep.AfterMD, policy),
			dest:     dest,
			before:   before,
			content:  rep.AfterMD,
			command:  "update",
			verify:   unchanged,
		})
		if err != nil {
			installFailed(err)
			continue
		}
		if !written {
			if err := status(cf, "UNCHANGED %s (content identical; skipped write)", name); err != nil {
				recordFailure(name, err)
			}
		}
	}
	if err := emitReports(cf, reports); err != nil {
		failures = append(failures, fmt.Sprintf("report: %v", err))
	}
	// Always written, even empty: a report from an earlier run must not
	// pass for this one.
	if err := writeHTML(cf, reports); err != nil {
		failures = append(failures, fmt.Sprintf("html: %v", err))
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d failure(s): %s", len(failures), strings.Join(failures, "; "))
	}
	if blocked > 0 {
		return cf.blockError(fmt.Sprintf("%d skill(s) not updated because of BLOCK findings", blocked))
	}
	return nil
}

// clashingSkills lists pairs of tracked skills ("a = b") whose destinations
// are the same file.
func clashingSkills(lf *upstream.Lockfile) []string {
	names := slices.Sorted(maps.Keys(lf.Skills))
	var out []string
	for i, a := range names {
		for _, b := range names[i+1:] {
			if sameFile(upstream.ExpandPath(lf.Skills[a].Dest), upstream.ExpandPath(lf.Skills[b].Dest)) {
				out = append(out, a+" = "+b)
			}
		}
	}
	return out
}

// skillCommit is one skill for commitSkill to install and record.
type skillCommit struct {
	lockPath string             // lockfile path
	name     string             // the skill's key in the lockfile
	entry    upstream.LockEntry // its new entry (UpdatedAt is set on commit)
	dest     string             // expanded destination path
	before   string             // fileDigest(dest) from before judging
	input    string             // the document that was judged
	content  string             // the sanitized SKILL.md to write
	command  string             // "pull" or "update", for the re-run hint
	// verify re-checks the freshly loaded lockfile under the lock.
	verify func(*upstream.Lockfile) error
}

// commitSkill installs one skill and records it, together, under the
// lockfile lock (held only for this, never across network or model calls).
// The destination must still hold what it did before judging, so nothing is
// overwritten unseen. If the lockfile can't be saved the file is restored:
// never leave an installation the lockfile doesn't describe.
func commitSkill(c skillCommit) (bool, error) {
	unlock, err := upstream.LockLockfile(c.lockPath)
	if err != nil {
		return false, err
	}
	defer unlock()
	lf, err := upstream.LoadLockfile(c.lockPath)
	if err != nil {
		return false, err
	}
	if err := c.verify(lf); err != nil {
		return false, err
	}
	dest := c.dest
	if d, err := fileDigest(dest); err != nil {
		return false, fmt.Errorf("can't read %s to be able to restore it if the lockfile can't be saved; not written: %w", dest, err)
	} else if d != c.before {
		return false, fmt.Errorf("%s changed while the new version was being judged; re-run %s", dest, c.command)
	}
	// Outputs may have appeared since the run checked them (a new symlink,
	// a lockfile moved into place): check again under the lock.
	if err := checkOutputs(map[string]string{"skill " + c.name: dest, "--lockfile": c.lockPath, "--lockfile lock": upstream.LockFilePath(c.lockPath)}); err != nil {
		return false, err
	}
	// Write and restore the file itself, never replacing a symlink with a copy.
	dest, err = upstream.RealPath(dest)
	if err != nil {
		return false, err
	}
	restore, err := snapshotFile(dest)
	if err != nil {
		return false, fmt.Errorf("can't read %s to be able to restore it if the lockfile can't be saved; not written: %w", dest, err)
	}
	// Checked again under the lock, against the file as it is now.
	if err := checkInstall(c.input, c.content, dest); err != nil {
		return false, err
	}
	written, err := writeFileIfChanged(dest, []byte(c.content))
	if err != nil {
		return false, err
	}
	entry := c.entry
	entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	lf.Skills[c.name] = entry
	if err := upstream.SaveLockfile(c.lockPath, lf); err != nil {
		if !written {
			return false, fmt.Errorf("saving the lockfile failed (%s was unchanged): %w", dest, err)
		}
		if rerr := restore(); rerr != nil {
			return false, fmt.Errorf("saving the lockfile failed (%v) and restoring %s failed too: %v", err, dest, rerr)
		}
		return false, fmt.Errorf("saving the lockfile failed; %s was restored: %w", dest, err)
	}
	return written, nil
}

// bodyEmpty reports whether a skill has nothing substantive outside its
// frontmatter: only structural blocks (rules, empty headings, bare list
// markers), as the circuit classifies them.
func bodyEmpty(content string) bool {
	return !slices.ContainsFunc(markdown.Split(content), circuit.Substantive)
}

// fileDigest identifies a file's current content: "" when it doesn't
// exist. Any other read error is returned: a file that can't be read is
// never taken for an absent one.
func fileDigest(path string) (string, error) {
	b, err := readSkillFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("can't read %s (%w); refusing to replace it", path, err)
	}
	return upstream.SHA256Hex(string(b)), nil
}

// snapshotFile returns a function that puts path back as it is now
// (removing it if it doesn't exist yet). path must be the physical file.
func snapshotFile(path string) (func() error, error) {
	b, err := readSkillFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return func() error { return os.Remove(path) }, nil
	}
	if err != nil {
		return nil, err
	}
	return func() error { return upstream.WriteAtomic(path, b) }, nil
}
