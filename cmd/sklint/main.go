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
	"sort"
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
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	if extra != nil {
		extra(fs)
	}
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return nil, cf, err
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
// with `--`, so a positional is never parsed as one.
func reorderFlags(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				if fl := fs.Lookup(name); fl != nil {
					if bf, ok := fl.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
						if i+1 < len(args) {
							i++
							flags = append(flags, args[i])
						}
					}
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(append(flags, "--"), pos...)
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
		runProviders()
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

func runProviders() {
	fmt.Printf("%-14s %-14s %-28s %-20s %s\n", "PROVIDER", "DRIVER", "DEFAULT MODEL", "ENV VAR", "NOTES")
	for _, p := range judge.BuiltinProviders {
		fmt.Printf("%-14s %-14s %-28s %-20s %s\n", p.Name, p.Driver, p.DefaultMod, p.EnvKey, p.Description)
	}
}

func runCache(args []string) error {
	store := cache.New("")
	if len(args) > 0 && args[0] == "clear" {
		if err := store.Clear(); err != nil {
			return err
		}
		fmt.Println("cache cleared:", cache.DefaultDir())
		return nil
	}
	if len(args) > 0 {
		return fmt.Errorf("unknown cache command %q (expected: sklint cache [clear])", args[0])
	}
	fmt.Println("cache dir:", cache.DefaultDir())
	return nil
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
	var files, skipped []string
	skip := func(format, shown string) {
		msg := fmt.Sprintf(format, render.Safe(shown))
		fmt.Fprintln(os.Stderr, "sklint: "+msg)
		skipped = append(skipped, msg)
	}
	// Each target is its own root with its own traversal policy (which
	// directories it has seen, which links it may follow); only the files
	// found are deduplicated, so the order of the targets doesn't matter.
	var seenDir map[string]bool
	seenFile := map[string]bool{}
	var seenInfo []os.FileInfo
	add := func(p string) {
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			real = p
		}
		if seenFile[real] {
			return
		}
		seenFile[real] = true
		// One file under two names (SKILL.md and skill.md on a
		// case-insensitive volume, hard links) is audited once.
		if fi, err := os.Stat(p); err == nil {
			if slices.ContainsFunc(seenInfo, func(o os.FileInfo) bool { return os.SameFile(o, fi) }) {
				return
			}
			seenInfo = append(seenInfo, fi)
		}
		files = append(files, p)
	}
	// walk scans display (resolved to its real path). bound is the directory
	// links must stay inside: the scanned directory, or a linked skill
	// directory's own real path once we followed it out of there. top marks
	// the scanned directory itself, whose direct children may link anywhere
	// (the `npx skills add` layout).
	var walk func(display, bound string, top bool) error
	walk = func(display, bound string, top bool) error {
		real, err := filepath.EvalSymlinks(display)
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
			rel, _ := filepath.Rel(real, p)
			shown := filepath.Join(display, rel)
			isSkillMD := strings.EqualFold(d.Name(), "SKILL.md")
			if d.IsDir() {
				if p != real && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "__pycache__") {
					return filepath.SkipDir
				}
				if p != real {
					if rp, err := filepath.EvalSymlinks(p); err == nil {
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
					target, terr := filepath.EvalSymlinks(p)
					if terr != nil {
						return nil
					}
					if within(target, bound) {
						return walk(shown, bound, false)
					}
					if inTop {
						// An installed skill linked from elsewhere: followed,
						// but said out loud, and its own links stay inside it.
						fmt.Fprintf(os.Stderr, "sklint: following %s -> %s (outside the scanned directory)\n", render.Safe(shown), render.Safe(target))
						return walk(shown, target, false)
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
				target, err := filepath.EvalSymlinks(p)
				skillDir, derr := filepath.EvalSymlinks(filepath.Dir(p))
				if err != nil || derr != nil || !within(target, skillDir) {
					skip("skipping %s (symlink to a file outside the skill directory; pass it explicitly to audit it)", shown)
					return nil
				}
			}
			add(shown)
			return nil
		})
	}
	for _, t := range targets {
		t = upstream.ExpandPath(t)
		fi, err := os.Stat(t)
		if err != nil {
			return nil, nil, err
		}
		if !fi.IsDir() {
			if !fi.Mode().IsRegular() {
				return nil, nil, fmt.Errorf("%s is not a regular file", t)
			}
			add(t) // named explicitly: trusted, symlink or not
			continue
		}
		root, err := filepath.EvalSymlinks(t)
		if err != nil {
			return nil, nil, err
		}
		seenDir = map[string]bool{}
		if err := walk(t, root, true); err != nil {
			return nil, nil, err
		}
	}
	sort.Strings(files)
	return files, skipped, nil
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
	if hasDotDot(p) {
		// `..` after a symlink is relative to the link's target, never
		// collapsed on the path as written. The file itself stays as named.
		dir, base := filepath.Split(p)
		if base == ".." || base == "." || base == "" {
			return "", fmt.Errorf("%s does not name a file", p)
		}
		return filepath.Join(canonical(dir), base), nil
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
	rep, err := analyzeOnce(ctx, label, source, opts, content, j, store, sem, noCache)
	if err != nil {
		return render.Report{}, err
	}
	rep.Input = input
	hadFM := markdown.HasFrontmatter(strings.ReplaceAll(content, "\r\n", "\n"))
	for pass := 0; rep.Counts["BLOCK"] == 0 && rep.AfterMD != content; pass++ {
		if pass == 3 {
			return render.Report{}, fmt.Errorf("sanitized output did not stabilise; refusing")
		}
		if markdown.HasFrontmatter(strings.ReplaceAll(rep.AfterMD, "\r\n", "\n")) != hadFM {
			return render.Report{}, fmt.Errorf("sanitizing would add or remove frontmatter; refusing")
		}
		next, err := analyzeOnce(ctx, label, source, opts, rep.AfterMD, j, store, sem, noCache)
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
			rep.Counts[string(it.Decision.Action)]++
		}
		rep.CacheHits += next.CacheHits
		rep.NetworkReq += next.NetworkReq
		content, rep.AfterMD = rep.AfterMD, next.AfterMD
	}
	rep.AfterLines = countLines(rep.AfterMD)
	rep.ElapsedMs = time.Since(t0).Milliseconds()
	return rep, nil
}

func analyzeOnce(ctx context.Context, label, source string, opts circuit.Options, content string, j judge.Judge, store *cache.Store, sem chan struct{}, noCache bool) (render.Report, error) {
	t0 := time.Now()
	blocks := markdown.Split(content)
	if len(blocks) > markdown.MaxBlocks {
		return render.Report{}, fmt.Errorf("more than the %d blocks sklint judges in one document; refusing", markdown.MaxBlocks)
	}
	results, cacheHits, netReqs, err := judgeBlocks(ctx, blocks, opts, j, store, sem, noCache)
	if err != nil {
		return render.Report{}, err
	}
	// Fail closed: hidden characters anywhere in the document must surface as
	// a BLOCK on some block, even ones no block carries.
	flagged := slices.ContainsFunc(results, func(it circuit.ItemResult) bool { return it.Facts.HasInvisibleUnicode })
	if !flagged && circuit.HasInvisibleUnicode(strings.TrimPrefix(content, "\ufeff")) {
		return render.Report{}, fmt.Errorf("hidden or control characters outside any judged block; refusing")
	}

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
		case circuit.ActionStrip, circuit.ActionBlock:
			// Never silently delete a YAML frontmatter block; frontmatter BLOCKs must
			// refuse to write rather than corrupting skill discovery/prompt caches.
			if it.Block.Kind != markdown.KindFrontmatter {
				edits = append(edits, markdown.LineEdit{StartLine: it.Block.StartLine, EndLine: it.Block.EndLine})
			}
		case circuit.ActionRewrite:
			edits = append(edits, markdown.LineEdit{StartLine: it.Block.StartLine, EndLine: it.Block.EndLine, Replacement: it.Decision.Replacement})
		}
	}

	afterMD := markdown.ApplyEdits(content, edits)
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
	}, nil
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
	if existing, err := readSkillFile(path); err == nil && bytes.Equal(existing, data) {
		return false, nil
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
		return fmt.Errorf("use either -w or -o, not both")
	}
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("specify at least one SKILL.md file or directory")
	}

	files, skipped, err := resolveSkillFilesSkipped(fs.Args())
	if err != nil {
		return err
	}
	if outFile != "" && len(files) > 1 {
		return fmt.Errorf("-o can only be used with a single input file")
	}
	// -o naming the input itself (the same directory entry) is an in-place
	// write, with its checks; another link to the same file is refused.
	if outFile != "" && len(files) == 1 && sameFile(outFile, files[0]) {
		if co, ci := canonical(outFile), canonical(files[0]); co != ci && !(strings.EqualFold(co, ci) && caseInsensitiveAt(co)) {
			return fmt.Errorf("-o names a hard link to the input; use -w or a new path")
		}
		writeInPlace, outFile = true, ""
	}
	outputs := map[string]string{"--html": cf.htmlOut, "-o": outFile, "--lockfile": cf.lockfile}
	for _, f := range files {
		outputs["input "+f] = f
	}
	if err := checkOutputs(outputs); err != nil {
		return err
	}
	if len(files) == 0 && len(skipped) == 0 {
		// A report from an earlier run must not pass for this one.
		if err := writeHTML(cf, []render.Report{}); err != nil {
			return err
		}
		return fmt.Errorf("no SKILL.md files found")
	}
	// Destinations are checked before anything is judged.
	if outFile != "" {
		if err := checkDest(outFile); err != nil {
			return err
		}
	}
	toStdout := stripMode && !writeInPlace && outFile == ""
	if toStdout && !cf.jsonOut && len(files) > 1 {
		return fmt.Errorf("strip prints one sanitized file to stdout; pass -w to write several in place")
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}
	sem := cf.semaphore()
	store := cache.New("")
	// Best effort: without a readable lockfile, rewrites are just reviewed.
	lf, _ := upstream.LoadLockfile(cf.lockfile)

	// Evaluate files concurrently over the shared HTTP/2 pool & semaphore.
	// docs bounds how many files are loaded at once (as many as blocks may be
	// judged at once); it is its own channel because a document holding a
	// block slot while it waits for block slots could deadlock.
	docs := cf.semaphore()
	reports := make([]render.Report, len(files))
	errs := make([]error, len(files))
	var wg sync.WaitGroup
	for i, path := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			docs <- struct{}{}
			defer func() { <-docs }()
			raw, err := readSkillFile(path)
			if err != nil {
				errs[i] = err
				return
			}
			// The file the result is for: the input, or -o's destination.
			dest := cmp.Or(outFile, path)
			opts := circuit.Options{Mode: mode, DestPath: absOrSame(dest), Lockfile: cf.customLockfile()}
			if lf != nil {
				// A tracked install: its own sklint rewrite is recognised by
				// the lockfile entry, exactly as update would.
				opts.DestPath, opts.Name, opts.SourceURL = trackedOptions(lf, dest, opts.DestPath)
			}
			reports[i], errs[i] = analyzeContent(context.Background(), labelForPath(path), path, opts, string(raw), j, store, sem, cf.noCache)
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
			reports[i] = j.errorReport(labelForPath(files[i]), files[i], e.Error())
			failures = append(failures, fmt.Sprintf("%s: %v", files[i], e))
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
		dest := outFile
		if writeInPlace {
			dest = files[i]
		}
		switch {
		case c["BLOCK"] > 0:
			msg := fmt.Sprintf("refusing to write %s: %d BLOCK finding(s) detected", cmp.Or(dest, files[i]), c["BLOCK"])
			fmt.Fprintln(os.Stderr, render.Safe(msg))
			blockRefusals = append(blockRefusals, msg)
		case dest != "":
			if err := writeSanitized(files[i], dest, writeInPlace, rep); err != nil {
				failures = append(failures, err.Error())
			}
		case emptied(rep):
			failures = append(failures, fmt.Sprintf("%s: %v", files[i], errEmptied))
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
			render.WriteTerminal(w, rep, cf.verbose)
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
func readSkillFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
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

// emptied reports whether sanitizing removed a non-empty document entirely.
func emptied(rep render.Report) bool {
	return strings.TrimSpace(rep.AfterMD) == "" && strings.TrimSpace(rep.Input) != ""
}

// writeSanitized writes a strip result to dest. In place, the input must
// still be what was judged.
func writeSanitized(input, dest string, inPlace bool, rep render.Report) error {
	if emptied(rep) {
		return fmt.Errorf("%s: %w", dest, errEmptied)
	}
	if inPlace {
		if cur, err := readSkillFile(input); err != nil || string(cur) != rep.Input {
			return fmt.Errorf("%s changed while it was being judged; not written", input)
		}
	}
	written, err := writeFileIfChanged(dest, []byte(rep.AfterMD))
	if err != nil {
		return fmt.Errorf("%s: %v", dest, err)
	}
	if written {
		fmt.Fprintf(os.Stderr, "wrote sanitized skill: %s (%d -> %d lines)\n", render.Safe(dest), rep.BeforeLines, rep.AfterLines)
	} else {
		fmt.Fprintf(os.Stderr, "unchanged skill (skipped write): %s (%d lines)\n", render.Safe(dest), rep.BeforeLines)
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
	if !hasDotDot(a) && !hasDotDot(b) && filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, rb := canonical(a), canonical(b)
	if ra == rb {
		return true
	}
	fa, ea := os.Stat(a)
	fb, eb := os.Stat(b)
	if ea == nil && eb == nil {
		return os.SameFile(fa, fb)
	}
	// A path that doesn't exist yet may still name the other file on a
	// case-insensitive volume (SKILL.md vs skill.md).
	return strings.EqualFold(ra, rb) && caseInsensitiveAt(ra)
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

// hasDotDot reports whether p has a `..` component.
func hasDotDot(p string) bool {
	return slices.Contains(strings.FieldsFunc(p, isSep), "..")
}

func isSep(r rune) bool { return r < 0x80 && os.IsPathSeparator(uint8(r)) }

// canonical is p's real path: walked one component at a time, each
// existing one resolved through its symlinks before the next applies, so
// `..` after a symlink goes up from the link's target, as the OS does.
// What doesn't exist yet is attached as written.
func canonical(p string) string {
	p = upstream.ExpandPath(p)
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return filepath.Clean(p)
		}
		p = wd + string(filepath.Separator) + p // not Join: it would collapse `..`
	}
	vol := filepath.VolumeName(p)
	cur := vol + string(filepath.Separator)
	parts := strings.FieldsFunc(p[len(vol):], isSep)
	for i, part := range parts {
		switch part {
		case ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		if _, err := os.Lstat(next); err != nil {
			return filepath.Join(append([]string{cur}, parts[i:]...)...)
		}
		if r, err := filepath.EvalSymlinks(next); err == nil {
			next = r
		}
		cur = next
	}
	return cur
}

// trackedOptions finds the lockfile entry installed at path and returns the
// destination (as recorded), name and source URL its rewrites carry. An
// untracked file keeps dest and gets no source: its rewrites are reviewed.
func trackedOptions(lf *upstream.Lockfile, path, dest string) (string, string, string) {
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
// input: an HTML report, lockfile, destination and inputs must all differ.
func checkOutputs(named map[string]string) error {
	type kv struct{ role, path string }
	var list []kv
	for role, p := range named {
		if p != "" {
			list = append(list, kv{role, p})
		}
	}
	// A report is never written through a link: say so before any judging.
	if h := named["--html"]; h != "" {
		if fi, err := os.Lstat(h); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("--html %s is a symlink; refusing to write a report through it", h)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].role < list[j].role })
	for i := range list {
		for j := i + 1; j < len(list); j++ {
			if sameFile(list[i].path, list[j].path) {
				return fmt.Errorf("%s and %s are the same file (%s)", list[i].role, list[j].role, list[i].path)
			}
		}
	}
	return nil
}

func absOrSame(p string) string {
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
		render.WriteTerminal(os.Stdout, rep, cf.verbose)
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
func status(cf commonFlags, format string, a ...any) {
	w := os.Stdout
	if cf.jsonOut {
		w = os.Stderr
	}
	fmt.Fprintln(w, render.Safe(fmt.Sprintf(format, a...)))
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
		return err
	}
	if fs.NArg() != 1 || outPath == "" {
		return fmt.Errorf("usage: sklint pull [flags] <url> -o <dest-path> (one URL)")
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
			if n == name && !same {
				return fmt.Errorf("lockfile already tracks a skill named %q at %s; pass --name to track this one separately", name, e.Dest)
			}
			if n != name && same {
				return fmt.Errorf("%s is already tracked as %q; pass --name %s to re-pull it", dest, n, n)
			}
		}
		return nil
	}
	if err := checkOutputs(map[string]string{"-o": dest, "--lockfile": cf.lockfile, "--html": cf.htmlOut}); err != nil {
		return err
	}
	if err := checkDest(dest); err != nil {
		return err
	}
	// What the destination and its lockfile entry hold before anything is
	// fetched: the commit refuses if either changes meanwhile.
	before := fileDigest(dest)
	var prior upstream.LockEntry
	tracked := false
	if lf, err := upstream.LoadLockfile(cf.lockfile); err != nil {
		if !dryRun {
			return err
		}
	} else {
		if !dryRun {
			if err := checkLock(lf); err != nil {
				return err
			}
		}
		prior, tracked = lf.Skills[name]
		// The report must not overwrite any installed skill.
		for n, e := range lf.Skills {
			if err := checkOutputs(map[string]string{"skill " + n: upstream.ExpandPath(e.Dest), "--html": cf.htmlOut}); err != nil {
				return err
			}
		}
	}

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
	switch {
	case rep.Counts["BLOCK"] > 0 || dryRun:
	case emptied(rep):
		installErr = errEmptied
	default:
		written, installErr = commitSkill(skillCommit{
			lockPath: cf.lockfile,
			name:     name,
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
	if dryRun {
		return nil
	}
	if installErr != nil {
		return installErr
	}
	if written {
		status(cf, "saved clean skill -> %s (tracked in %s)", dest, cf.lockfile)
	} else {
		status(cf, "unchanged skill (skipped write) -> %s (tracked in %s)", dest, cf.lockfile)
	}
	return nil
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
	if l := absOrSame(f.lockfile); l != absOrSame(defaultLockfile()) {
		return l
	}
	return ""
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
		return fmt.Errorf("update takes no arguments; it refreshes every skill in %s", cf.lockfile)
	}
	keepExistingFM := fm.keepExisting()
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	if err := checkOutputs(map[string]string{"--lockfile": cf.lockfile, "--html": cf.htmlOut}); err != nil {
		return err
	}
	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	if len(lf.Skills) == 0 {
		status(cf, "no upstream skills tracked in %s", cf.lockfile)
		if err := writeHTML(cf, []render.Report{}); err != nil {
			return err
		}
		if cf.jsonOut {
			return emitReports(cf, []render.Report{})
		}
		return nil
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}
	policy := policyID(mode, j)
	for n, e := range lf.Skills {
		if err := checkOutputs(map[string]string{"skill " + n: upstream.ExpandPath(e.Dest), "--lockfile": cf.lockfile, "--html": cf.htmlOut}); err != nil {
			return err
		}
	}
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
		before := fileDigest(dest)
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
			if fileDigest(dest) != before {
				err := fmt.Errorf("%s changed while it was being checked; re-run update", dest)
				reports = append(reports, j.errorReport(name, source, err.Error()))
				recordAndPrintFailure(name, err)
				continue
			}
			status(cf, "UNCHANGED %s (304 Not Modified)", name)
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
		if dryRun {
			continue
		}
		// The report tells what was installed.
		installFailed := func(err error) {
			reports[len(reports)-1].InstallError = err.Error()
			recordAndPrintFailure(name, err)
		}
		if emptied(rep) {
			installFailed(errEmptied)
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
			status(cf, "UNCHANGED %s (content identical; skipped write)", name)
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
	if fileDigest(dest) != c.before {
		return false, fmt.Errorf("%s changed while the new version was being judged; re-run %s", dest, c.command)
	}
	// Outputs may have appeared since the run checked them (a new symlink,
	// a lockfile moved into place): check again under the lock.
	if err := checkOutputs(map[string]string{"skill " + c.name: dest, "--lockfile": c.lockPath}); err != nil {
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
	// Upstream emptied to its frontmatter never replaces a skill with a body.
	if cur, err := readSkillFile(dest); err == nil && bodyEmpty(c.content) && !bodyEmpty(string(cur)) {
		return false, fmt.Errorf("upstream has no content outside its frontmatter; refusing to replace %s", dest)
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

// bodyEmpty reports whether a skill has nothing outside its frontmatter.
func bodyEmpty(content string) bool {
	content = strings.TrimPrefix(strings.ReplaceAll(content, "\r\n", "\n"), "\ufeff")
	_, rest, _ := markdown.ExtractFrontmatter(content)
	return strings.TrimSpace(rest) == ""
}

// fileDigest identifies a file's current content: "" when it doesn't exist,
// "?" when it can't be read.
func fileDigest(path string) string {
	b, err := readSkillFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return "?"
	}
	return upstream.SHA256Hex(string(b))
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
