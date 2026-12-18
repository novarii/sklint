package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/novarii/sklint/internal/cache"
	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
	"github.com/novarii/sklint/internal/markdown"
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
	fs.BoolVar(&f.ci, "ci", false, "Exit non-zero if any BLOCK finding (or STRIP when used with lint)")
	fs.StringVar(&f.lockfile, "lockfile", defaultLockfile(), "Lockfile path for pull/update tracking")
}

// reorderFlags moves flags appearing after positional arguments ahead of them so
// `sklint pull <url> -o <dest>` works just like `sklint pull -o <dest> <url>`.
func reorderFlags(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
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
	return append(flags, pos...)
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
	cfg      judge.Config
	provider string
	model    string
	once     sync.Once
	real     judge.Judge
	err      error
}

func newLazyJudge(cf commonFlags) (*lazyJudge, error) {
	prov := cf.provider
	if prov == "" {
		prov = autoDetectProviderFast()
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
			Timeout:    time.Duration(cf.timeoutSec) * time.Second,
			MaxRetries: cf.maxRetries,
		},
		provider: spec.Name,
		model:    mod,
	}, nil
}

func autoDetectProviderFast() string {
	for _, name := range []string{"typesafe", "gemini", "openrouter", "openai", "liquid", "nace", "groq", "cerebras"} {
		spec, _ := judge.LookupProvider(name)
		if os.Getenv(spec.EnvKey) != "" {
			return name
		}
	}
	return "typesafe"
}

func (l *lazyJudge) Provider() string { return l.provider }
func (l *lazyJudge) Model() string    { return l.model }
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
		fmt.Fprintf(os.Stderr, "sklint: %v\n", err)
		os.Exit(1)
	}
}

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
	fmt.Println("cache dir:", cache.DefaultDir())
	return nil
}

func resolveSkillFiles(targets []string) ([]string, error) {
	var files []string
	for _, t := range targets {
		t = upstream.ExpandPath(t)
		fi, err := os.Stat(t)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			files = append(files, t)
			continue
		}
		err = filepath.WalkDir(t, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "__pycache__" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.EqualFold(d.Name(), "SKILL.md") {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}

// lockDest returns the destination as recorded in the lockfile: a ~/ path is
// kept as written (portable across machines), anything else made absolute.
func lockDest(p string) (string, error) {
	if strings.HasPrefix(p, "~/") || filepath.IsAbs(p) {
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

func analyzeContent(ctx context.Context, label, source string, opts circuit.Options, content string, j judge.Judge, store *cache.Store, sf *cache.Group, sem chan struct{}, noCache bool) (render.Report, error) {
	t0 := time.Now()
	blocks := markdown.Split(content)
	results := make([]circuit.ItemResult, len(blocks))

	var cacheHits int64
	var netReqs int64
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup

	for i, b := range blocks {
		facts := circuit.ComputeFacts(b)
		if circuit.ShouldSkipJudge(facts) {
			scores := map[string]float64{}
			results[i] = circuit.ItemResult{
				Block:    b,
				Facts:    facts,
				Scores:   scores,
				Decision: circuit.Decide(facts, scores, opts),
				Model:    "skipped",
			}
			continue
		}

		wg.Add(1)
		go func(idx int, blk markdown.Block, f circuit.Facts) {
			defer wg.Done()
			key := cache.Key(j.Provider(), j.Model(), blk)
			if !noCache {
				if e, ok := store.Get(j.Provider(), j.Model(), key); ok {
					atomic.AddInt64(&cacheHits, 1)
					results[idx] = circuit.ItemResult{
						Block:    blk,
						Facts:    f,
						Scores:   e.Scores,
						Decision: circuit.Decide(f, e.Scores, opts),
						Cached:   true,
						Model:    e.Model,
					}
					return
				}
			}

			entry, err := sf.Do(key, func() (cache.Entry, error) {
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					return cache.Entry{}, ctx.Err()
				}
				defer func() { <-sem }()
				atomic.AddInt64(&netReqs, 1)
				res, err := j.Evaluate(ctx, blk, circuit.Questions)
				if err != nil {
					return cache.Entry{}, err
				}
				e := cache.Entry{Model: res.Model, Scores: res.Scores}
				if !noCache {
					store.Put(j.Provider(), j.Model(), key, e)
				}
				return e, nil
			})
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("block %d (L%d-%d): %w", idx, blk.StartLine, blk.EndLine, err)
				}
				errMu.Unlock()
				return
			}
			results[idx] = circuit.ItemResult{
				Block:    blk,
				Facts:    f,
				Scores:   entry.Scores,
				Decision: circuit.Decide(f, entry.Scores, opts),
				Model:    entry.Model,
			}
		}(i, b, facts)
	}
	wg.Wait()
	if firstErr != nil {
		return render.Report{}, firstErr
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
		CacheHits:   int(cacheHits),
		NetworkReq:  int(netReqs),
		Counts:      counts,
		Items:       results,
		AfterMD:     afterMD,
	}, nil
}

// writeFileIfChanged writes data to path only if the file does not exist or its bytes differ.
// Skipping no-op writes prevents spurious chokidar / fileWatcher reload events in agent harnesses.
func writeFileIfChanged(path string, data []byte) (bool, error) {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// applyFrontmatterPolicy splices existing on-disk YAML frontmatter onto afterMD when preserveFM
// is enabled and dest already exists on disk, printing any upstream frontmatter diff to stderr.
func applyFrontmatterPolicy(dest, afterMD string, preserveFM bool, stderr io.Writer) string {
	if !preserveFM {
		return afterMD
	}
	existing, err := os.ReadFile(dest)
	if err != nil {
		return afterMD
	}
	merged, oldFM, newFM, changed := markdown.SpliceFrontmatter(string(existing), afterMD)
	if changed && stderr != nil {
		fmt.Fprintf(stderr, "note: preserved on-disk YAML frontmatter for %s to protect harness prompt caches (re-run with --update-frontmatter between sessions to apply):\n%s",
			dest, markdown.FrontmatterDiff(oldFM, newFM))
	}
	return merged
}

func runLint(args []string, stripMode bool) error {
	fs := flag.NewFlagSet("lint", flag.ExitOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	var writeInPlace bool
	var outFile string
	fs.BoolVar(&writeInPlace, "w", false, "Write sanitized output in-place (strip mode)")
	fs.StringVar(&outFile, "o", "", "Write sanitized output to file (strip mode, single input)")
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return err
	}
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("specify at least one SKILL.md file or directory")
	}

	files, err := resolveSkillFiles(fs.Args())
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no SKILL.md files found")
	}
	if outFile != "" && len(files) > 1 {
		return fmt.Errorf("-o can only be used with a single input file")
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}

	conc := cf.concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	store := cache.New("")
	sf := &cache.Group{}
	ctx := context.Background()

	// Evaluate all files concurrently over the shared HTTP/2 pool & semaphore.
	reports := make([]render.Report, len(files))
	errs := make([]error, len(files))
	var wg sync.WaitGroup
	for idx, f := range files {
		wg.Add(1)
		go func(i int, path string) {
			defer wg.Done()
			raw, err := os.ReadFile(path)
			if err != nil {
				errs[i] = err
				return
			}
			rep, err := analyzeContent(ctx, labelForPath(path), path, circuit.Options{Mode: mode}, string(raw), j, store, sf, sem, cf.noCache)
			if err != nil {
				errs[i] = err
				return
			}
			reports[i] = rep
		}(idx, f)
	}
	wg.Wait()

	var collectedErrs []string
	for i, e := range errs {
		if e != nil {
			reports[i] = render.Report{
				Label:    labelForPath(files[i]),
				Source:   files[i],
				Provider: j.Provider(),
				Model:    j.Model(),
				Error:    e.Error(),
			}
			collectedErrs = append(collectedErrs, fmt.Sprintf("%s: %v", files[i], e))
		}
	}

	hasBlock := false
	hasStrip := false
	for idx, rep := range reports {
		if rep.Error != "" {
			continue
		}
		if rep.Counts["BLOCK"] > 0 {
			hasBlock = true
		}
		if rep.Counts["STRIP"] > 0 {
			hasStrip = true
		}
		if stripMode {
			dest := outFile
			if writeInPlace {
				dest = files[idx]
			}
			if rep.Counts["BLOCK"] > 0 {
				target := dest
				if target == "" {
					target = files[idx]
				}
				msg := fmt.Sprintf("refusing to write %s: %d BLOCK finding(s) detected", target, rep.Counts["BLOCK"])
				fmt.Fprintln(os.Stderr, msg)
				collectedErrs = append(collectedErrs, msg)
				continue
			}
			if dest != "" {
				written, err := writeFileIfChanged(dest, []byte(rep.AfterMD))
				if err != nil {
					collectedErrs = append(collectedErrs, fmt.Sprintf("%s: %v", dest, err))
					continue
				}
				if written {
					fmt.Fprintf(os.Stderr, "wrote sanitized skill: %s (%d -> %d lines)\n", dest, rep.BeforeLines, rep.AfterLines)
				} else {
					fmt.Fprintf(os.Stderr, "unchanged skill (skipped write): %s (%d lines)\n", dest, rep.BeforeLines)
				}
			} else if !cf.jsonOut {
				fmt.Print(rep.AfterMD)
			}
		}
	}

	if cf.htmlOut != "" {
		if err := render.WriteHTML(reports, cf.htmlOut); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "wrote HTML diff: %s\n", cf.htmlOut)
	}

	if cf.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(reports); err != nil {
			return err
		}
	} else if !stripMode || writeInPlace || outFile != "" {
		for _, rep := range reports {
			render.WriteTerminal(os.Stdout, rep, cf.verbose)
		}
	}

	if len(collectedErrs) > 0 {
		return fmt.Errorf("%d file(s) failed: %s", len(collectedErrs), strings.Join(collectedErrs, "; "))
	}
	if cf.ci && (hasBlock || (!stripMode && hasStrip)) {
		os.Exit(3)
	}
	return nil
}

func runPull(args []string) error {
	fs := flag.NewFlagSet("pull", flag.ExitOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	var outPath, name string
	var dryRun, preserveFM, updateFM bool
	fs.StringVar(&outPath, "o", "", "Destination SKILL.md path (required)")
	fs.StringVar(&name, "name", "", "Skill name in lockfile (defaults to parent dir name)")
	fs.BoolVar(&dryRun, "dry-run", false, "Sanitize and report without writing files")
	fs.BoolVar(&preserveFM, "preserve-frontmatter", true, "Preserve existing on-disk YAML frontmatter when updating an existing skill (protects harness prompt caches)")
	fs.BoolVar(&updateFM, "update-frontmatter", false, "Overwrite on-disk YAML frontmatter with upstream changes (overrides --preserve-frontmatter)")
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return err
	}
	keepExistingFM := preserveFM && !updateFM
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	if fs.NArg() < 1 || outPath == "" {
		return fmt.Errorf("usage: sklint pull [flags] <url> -o <dest-path>")
	}
	rawURL := fs.Arg(0)
	// Stored absolute (or under ~/), so `sklint update` writes the same file from any directory.
	outPath, err = lockDest(outPath)
	if err != nil {
		return err
	}
	dest := upstream.ExpandPath(outPath)
	explicitName := name != ""
	if name == "" {
		name = labelForPath(dest)
	}
	if !dryRun {
		lf, err := upstream.LoadLockfile(cf.lockfile)
		if err != nil {
			return err
		}
		if prev, ok := lf.Skills[name]; ok && upstream.ExpandPath(prev.Dest) != dest {
			if explicitName {
				return fmt.Errorf("lockfile already tracks %q at %s; pick another --name", name, prev.Dest)
			}
			return fmt.Errorf("lockfile already tracks a skill named %q at %s; pass --name to track this one separately", name, prev.Dest)
		}
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}

	ctx := context.Background()
	httpClient := judge.NewHTTPClient(time.Duration(cf.timeoutSec) * time.Second)
	fetched, err := upstream.Fetch(ctx, httpClient, rawURL, "", "")
	if err != nil {
		return err
	}

	conc := cf.concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	rep, err := analyzeContent(ctx, name, rawURL, circuit.Options{Mode: mode, DestPath: outPath}, fetched.Content, j, cache.New(""), &cache.Group{}, sem, cf.noCache)
	if err != nil {
		return err
	}
	if cf.htmlOut != "" {
		if err := render.WriteHTML([]render.Report{rep}, cf.htmlOut); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "wrote HTML diff: %s\n", cf.htmlOut)
	}
	render.WriteTerminal(os.Stdout, rep, cf.verbose)

	if rep.Counts["BLOCK"] > 0 {
		return fmt.Errorf("refusing to write %s: %d BLOCK finding(s) detected", dest, rep.Counts["BLOCK"])
	}
	finalMD := applyFrontmatterPolicy(dest, rep.AfterMD, keepExistingFM, os.Stderr)
	if dryRun {
		return nil
	}
	written, err := writeFileIfChanged(dest, []byte(finalMD))
	if err != nil {
		return err
	}

	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	lf.Skills[name] = upstream.LockEntry{
		URL:            rawURL,
		Dest:           outPath,
		ETag:           fetched.ETag,
		LastModified:   fetched.LastModified,
		UpstreamSHA256: fetched.SHA256,
		CleanSHA256:    upstream.SHA256Hex(finalMD),
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	if err := upstream.SaveLockfile(cf.lockfile, lf); err != nil {
		return err
	}
	if written {
		fmt.Printf("saved clean skill -> %s (tracked in %s)\n", dest, cf.lockfile)
	} else {
		fmt.Printf("unchanged skill (skipped write) -> %s (tracked in %s)\n", dest, cf.lockfile)
	}
	return nil
}

func runUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	var dryRun, preserveFM, updateFM bool
	fs.BoolVar(&dryRun, "dry-run", false, "Check and report without writing files")
	fs.BoolVar(&preserveFM, "preserve-frontmatter", true, "Preserve existing on-disk YAML frontmatter when updating an existing skill (protects harness prompt caches)")
	fs.BoolVar(&updateFM, "update-frontmatter", false, "Overwrite on-disk YAML frontmatter with upstream changes (overrides --preserve-frontmatter)")
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return err
	}
	keepExistingFM := preserveFM && !updateFM
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	if len(lf.Skills) == 0 {
		fmt.Println("no upstream skills tracked in", cf.lockfile)
		return nil
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}

	ctx := context.Background()
	httpClient := judge.NewHTTPClient(time.Duration(cf.timeoutSec) * time.Second)
	store := cache.New("")
	sf := &cache.Group{}
	conc := cf.concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	var reports []render.Report

	names := make([]string, 0, len(lf.Skills))
	for k := range lf.Skills {
		names = append(names, k)
	}
	sort.Strings(names)

	for _, name := range names {
		entry := lf.Skills[name]
		fetched, err := upstream.Fetch(ctx, httpClient, entry.URL, entry.ETag, entry.LastModified)
		if err != nil {
			return fmt.Errorf("update %s: %w", name, err)
		}
		if fetched.NotModified {
			fmt.Printf("UNCHANGED %s (304 Not Modified)\n", name)
			continue
		}
		rep, err := analyzeContent(ctx, name, entry.URL, circuit.Options{Mode: mode, DestPath: entry.Dest}, fetched.Content, j, store, sf, sem, cf.noCache)
		if err != nil {
			return err
		}
		reports = append(reports, rep)
		render.WriteTerminal(os.Stdout, rep, cf.verbose)
		if rep.Counts["BLOCK"] > 0 {
			fmt.Fprintf(os.Stderr, "SKIPPED %s: %d BLOCK finding(s)!\n", name, rep.Counts["BLOCK"])
			continue
		}
		dest := upstream.ExpandPath(entry.Dest)
		finalMD := applyFrontmatterPolicy(dest, rep.AfterMD, keepExistingFM, os.Stderr)
		if !dryRun {
			written, err := writeFileIfChanged(dest, []byte(finalMD))
			if err != nil {
				return err
			}
			if !written {
				fmt.Printf("UNCHANGED %s (content identical; skipped write)\n", name)
			}
			entry.ETag = fetched.ETag
			entry.LastModified = fetched.LastModified
			entry.UpstreamSHA256 = fetched.SHA256
			entry.CleanSHA256 = upstream.SHA256Hex(finalMD)
			entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			lf.Skills[name] = entry
		}
	}
	if cf.htmlOut != "" && len(reports) > 0 {
		if err := render.WriteHTML(reports, cf.htmlOut); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "wrote HTML diff: %s\n", cf.htmlOut)
	}
	if !dryRun {
		return upstream.SaveLockfile(cf.lockfile, lf)
	}
	return nil
}
