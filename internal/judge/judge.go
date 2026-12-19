package judge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/jsonx"
	"github.com/novarii/sklint/internal/markdown"
	"github.com/novarii/sklint/internal/redact"
)

type Result struct {
	Scores map[string]float64
	Model  string
}

// completeScores fails closed: every question must have exactly one finite
// probability in [0,1]. A missing or malformed answer is an error, never a 0.
func completeScores(provider string, qs []circuit.Question, got map[string]*float64) (map[string]float64, error) {
	scores := make(map[string]float64, len(qs))
	for _, q := range qs {
		v, ok := got[q.ID]
		if !ok || v == nil {
			return nil, fmt.Errorf("%s response is missing an answer for %q", provider, q.ID)
		}
		if math.IsNaN(*v) || *v < 0 || *v > 1 {
			return nil, fmt.Errorf("%s response has an out-of-range probability %v for %q", provider, *v, q.ID)
		}
		scores[q.ID] = *v
	}
	return scores, nil
}

// ValidScores reports whether a (cached) score map answers every question.
func ValidScores(qs []circuit.Question, scores map[string]float64) bool {
	for _, q := range qs {
		v, ok := scores[q.ID]
		if !ok || math.IsNaN(v) || v < 0 || v > 1 {
			return false
		}
	}
	return true
}

// Judge is the single swappable interface for every System-One / decision / fast-LLM backend.
type Judge interface {
	Provider() string
	Model() string
	Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (Result, error)
}

func buildStateMap(b markdown.Block) map[string]any {
	state := map[string]any{
		"block": map[string]any{
			"heading":        b.Heading,
			"is_frontmatter": b.Kind == markdown.KindFrontmatter,
			"text":           b.Text,
		},
	}
	if b.SkillName != "" {
		state["skill_name"] = b.SkillName
	}
	if b.SkillDescription != "" {
		state["skill_description"] = b.SkillDescription
	}
	return state
}

type ProviderSpec struct {
	Name        string
	Driver      string // "systemone" | "gemini" | "openai" | "openai-compat"
	BaseURL     string
	DefaultMod  string
	EnvKey      string
	Description string
}

// BuiltinProviders covers every major Dec 2026 System-One / Decision API + fast JSON fallbacks.
var BuiltinProviders = []ProviderSpec{
	{
		Name:        "typesafe",
		Driver:      "systemone",
		BaseURL:     "https://api.typesafe.ai/v1/systemone",
		DefaultMod:  "jev-1.16.0",
		EnvKey:      "TYPESAFE_API_KEY",
		Description: "TypeSafe Jev (24-mo LTS, ~95ms, $0.042/1M in, $0 out)",
	},
	{
		Name:        "gemini",
		Driver:      "gemini",
		BaseURL:     "https://generativelanguage.googleapis.com/v1beta/decisions",
		DefaultMod:  "gemini-decision-2",
		EnvKey:      "GEMINI_API_KEY",
		Description: "Google Gemini Decision 2 (78.6 AA, ~123ms, free 200 RPM tier)",
	},
	{
		Name:        "openrouter",
		Driver:      "systemone",
		BaseURL:     "https://openrouter.ai/api/v1/systemone",
		DefaultMod:  "typesafe/jev-1.16.0",
		EnvKey:      "OPENROUTER_API_KEY",
		Description: "OpenRouter System-One gateway (routes Jev, Gemini, Liquid, Nemotron)",
	},
	{
		Name:        "openai",
		Driver:      "openai",
		BaseURL:     "https://api.openai.com/v1/decisions",
		DefaultMod:  "gpt-6-luna",
		EnvKey:      "OPENAI_API_KEY",
		Description: "OpenAI Decisions API (predicate array, 1M ctx, prompt cache)",
	},
	{
		Name:        "liquid",
		Driver:      "systemone",
		BaseURL:     "https://api.liquid.ai/decisions/v1/systemone",
		DefaultMod:  "d1.3",
		EnvKey:      "LIQUID_API_KEY",
		Description: "Liquid AI d1.3 / d1.3-ultra (~150ms, $0.02/1M in)",
	},
	{
		Name:        "nace",
		Driver:      "systemone",
		BaseURL:     "https://console.nace.ai/v1/systemone",
		DefaultMod:  "drex-max-v2",
		EnvKey:      "NACE_API_KEY",
		Description: "Nace AI Drex Max v2 (~171ms, 262k ctx)",
	},
	{
		Name:        "fastino",
		Driver:      "systemone",
		BaseURL:     "https://api.fastino.ai/v1/systemone",
		DefaultMod:  "glide-v1.3",
		EnvKey:      "FASTINO_API_KEY",
		Description: "Fastino GLiDE v1.3 (#1 AA Decision Index v2.1)",
	},
	{
		Name:        "nemotron",
		Driver:      "systemone",
		BaseURL:     "http://127.0.0.1:8000/v1/systemone",
		DefaultMod:  "nvidia/Nemotron-3.5-Decision-8B",
		EnvKey:      "NEMOTRON_API_KEY",
		Description: "Self-hosted NVIDIA Nemotron-3.5-Decision-8B (vLLM/SGLang)",
	},
	{
		Name:        "groq",
		Driver:      "openai-compat",
		BaseURL:     "https://api.groq.com/openai/v1/chat/completions",
		DefaultMod:  "openai/gpt-oss-20b",
		EnvKey:      "GROQ_API_KEY",
		Description: "Groq strict-JSON fallback (~150-300ms, free tier)",
	},
	{
		Name:        "cerebras",
		Driver:      "openai-compat",
		BaseURL:     "https://api.cerebras.ai/v1/chat/completions",
		DefaultMod:  "gpt-oss-120b",
		EnvKey:      "CEREBRAS_API_KEY",
		Description: "Cerebras strict-JSON fallback (~3000 tok/s)",
	},
	{
		Name:        "openai-compat",
		Driver:      "openai-compat",
		BaseURL:     "http://127.0.0.1:11434/v1/chat/completions",
		DefaultMod:  "qwen3:8b",
		EnvKey:      "SKLINT_API_KEY",
		Description: "Generic OpenAI-compatible /v1/chat/completions (Ollama, vLLM, etc.)",
	},
}

func LookupProvider(name string) (ProviderSpec, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, p := range BuiltinProviders {
		if p.Name == name {
			return p, true
		}
	}
	return ProviderSpec{}, false
}

type Config struct {
	Provider   string
	Model      string
	BaseURL    string
	APIKey     string
	Timeout    time.Duration
	MaxRetries int
}

// NewHTTPClient returns a shared, low-footprint HTTP/2 pooled client tuned for high fan-out.
func NewHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 60 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		MaxConnsPerHost:       64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		// Judge POSTs carry API keys and skill text: never follow a redirect
		// to another origin with them.
		// (Go turns a redirected POST into a GET before asking, so refuse all.)
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func New(cfg Config) (Judge, error) {
	if cfg.Provider == "" {
		cfg.Provider = AutoDetectProvider()
	}
	spec, ok := LookupProvider(cfg.Provider)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (run `sklint providers` to list supported backends)", cfg.Provider)
	}
	model := cfg.Model
	if model == "" {
		model = spec.DefaultMod
	}
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = spec.BaseURL
	}
	apiKey := cfg.APIKey
	if apiKey == "" && spec.EnvKey != "" {
		apiKey = resolveKey(spec.EnvKey)
	}
	// Local endpoints (nemotron / openai-compat localhost) may run without auth.
	isLocal := isLoopback(baseURL)
	if apiKey == "" && !isLocal {
		return nil, fmt.Errorf("missing API key for provider %q: set %s (or pass --api-key)", spec.Name, spec.EnvKey)
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	client := NewHTTPClient(cfg.Timeout)
	client.Transport = refuseRedirects{client.Transport}
	b := driver{
		provider:   spec.Name,
		endpoint:   baseURL,
		model:      model,
		apiKey:     apiKey,
		client:     client,
		maxRetries: cfg.MaxRetries,
	}
	var j Judge
	switch spec.Driver {
	case "systemone":
		j = &SystemOneJudge{b}
	case "gemini":
		j = &GeminiJudge{b}
	case "openai":
		j = &OpenAIDecisionsJudge{b}
	case "openai-compat":
		j = &OpenAICompatJudge{b}
	default:
		return nil, fmt.Errorf("unsupported driver %q", spec.Driver)
	}
	return redacting{j, secrets(apiKey)}, nil
}

// minSecretLen: shorter values are no real key, and replacing them would
// garble every message.
const minSecretLen = 4

// secrets lists the configured key and every provider key env var's value.
func secrets(apiKey string) []string {
	out := []string{apiKey}
	for _, p := range BuiltinProviders {
		out = append(out, strings.TrimSpace(os.Getenv(p.EnvKey)))
	}
	out = slices.DeleteFunc(out, func(s string) bool { return len(s) < minSecretLen })
	// Longest first: a key that is a prefix of another must not replace
	// the start of the longer one and leave its suffix in the message.
	slices.SortStableFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// redacting wraps a judge so no error it returns carries an API key: a
// provider may echo the key it was sent ("Invalid API key: ...").
type redacting struct {
	Judge
	secrets []string
}

func (r redacting) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (Result, error) {
	res, err := r.Judge.Evaluate(ctx, b, qs)
	if err == nil {
		return res, nil
	}
	msg := err.Error()
	for _, s := range r.secrets {
		msg = strings.ReplaceAll(msg, s, "[redacted]")
	}
	if msg != err.Error() {
		return res, errors.New(msg)
	}
	return res, err
}

// errRedirect: the judge answered with a redirect. Judge POSTs carry API
// keys and skill text, so none is followed, and its Location (which may be
// signed) is never quoted.
var errRedirect = errors.New("judge answered with a redirect; refusing")

// refuseRedirects turns any 3xx into errRedirect before the client sees it:
// the client's own error for an unparseable Location quotes it.
type refuseRedirects struct{ next http.RoundTripper }

func (t refuseRedirects) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err == nil && resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		resp.Body.Close()
		return nil, errRedirect
	}
	return resp, err
}

// driver holds what every backend shares: endpoint, credentials, HTTP client.
type driver struct {
	provider   string
	endpoint   string
	model      string
	apiKey     string
	client     *http.Client
	maxRetries int
}

func (d *driver) Provider() string { return d.provider }
func (d *driver) Model() string    { return d.model }

// bearer is the Authorization header, omitted for keyless local endpoints.
func (d *driver) bearer() map[string]string {
	if d.apiKey == "" {
		return nil
	}
	return map[string]string{"Authorization": "Bearer " + d.apiKey}
}

// post sends req as JSON with retries and decodes the reply into resp.
// failedMsg prefixes transport/HTTP errors and invalidMsg decode errors
// (each driver keeps its own wording).
func (d *driver) post(ctx context.Context, failedMsg, invalidMsg string, headers map[string]string, req, resp any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err := doJSONWithRetry(ctx, d.client, d.endpoint, headers, body, d.maxRetries)
	if err != nil {
		return fmt.Errorf("%s: %w", failedMsg, err)
	}
	// A key given twice anywhere (an answer, a probability, "answers")
	// would otherwise decode as its last value: refuse it.
	if err := jsonx.UniqueKeys(raw); err != nil {
		return fmt.Errorf("%s: %w", invalidMsg, err)
	}
	if err := json.Unmarshal(raw, resp); err != nil {
		return fmt.Errorf("%s: %w", invalidMsg, err)
	}
	return nil
}

// result validates the answers (fail closed) and names the model that gave them.
func (d *driver) result(qs []circuit.Question, got map[string]*float64, model string) (Result, error) {
	scores, err := completeScores(d.provider, qs, got)
	if err != nil {
		return Result{}, err
	}
	if model == "" {
		model = d.model
	}
	return Result{Scores: scores, Model: model}, nil
}

// AutoDetectOrder is the provider preference when none is given: native
// System-One / Decision APIs first, then strict-JSON fallbacks.
var AutoDetectOrder = []string{"typesafe", "gemini", "openrouter", "openai", "liquid", "nace", "fastino", "groq", "cerebras"}

func isLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// AutoDetectProvider picks the first provider in AutoDetectOrder whose key is
// set in the environment or, failing that, stored in the Doppler project
// (SKLINT_DOPPLER_PROJECT) that resolveKey would read it from.
func AutoDetectProvider() string {
	for _, name := range AutoDetectOrder {
		spec, _ := LookupProvider(name)
		if strings.TrimSpace(os.Getenv(spec.EnvKey)) != "" {
			return name
		}
	}
	if names := dopplerNames(); names != nil {
		for _, name := range AutoDetectOrder {
			if spec, _ := LookupProvider(name); names[spec.EnvKey] {
				return name
			}
		}
	}
	return "typesafe"
}

// dopplerTimeout bounds each Doppler CLI call: a hung CLI must not hang sklint.
var dopplerTimeout = 10 * time.Second

// doppler runs the Doppler CLI against SKLINT_DOPPLER_PROJECT (and
// SKLINT_DOPPLER_CONFIG) and returns its output, or false when Doppler is not
// configured, not installed, or fails.
func doppler(args ...string) ([]byte, bool) {
	proj := strings.TrimSpace(os.Getenv("SKLINT_DOPPLER_PROJECT"))
	if proj == "" {
		return nil, false
	}
	if _, err := exec.LookPath("doppler"); err != nil {
		return nil, false
	}
	args = append(args, "-p", proj, "--no-check-version")
	if cfg := strings.TrimSpace(os.Getenv("SKLINT_DOPPLER_CONFIG")); cfg != "" {
		args = append(args, "-c", cfg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dopplerTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "doppler", args...).Output()
	return out, err == nil
}

// dopplerNames lists the secret names (never values) in the Doppler project.
func dopplerNames() map[string]bool {
	out, ok := doppler("secrets", "--only-names", "--json")
	if !ok {
		return nil
	}
	var names map[string]json.RawMessage
	if json.Unmarshal(out, &names) != nil {
		return nil
	}
	set := make(map[string]bool, len(names))
	for k := range names {
		set[k] = true
	}
	return set
}

func resolveKey(envName string) string {
	if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
		return v
	}
	// Optional Doppler fallback when SKLINT_DOPPLER_PROJECT is explicitly set.
	if out, ok := doppler("secrets", "get", envName, "--plain"); ok {
		return strings.TrimSpace(string(out))
	}
	return ""
}

// doJSONWithRetry executes a JSON POST with jittered exponential backoff and Retry-After handling.
func doJSONWithRetry(ctx context.Context, client *http.Client, url string, headers map[string]string, body []byte, maxRetries int) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("POST %s: invalid request", redact.URL(url))
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "sklint/0.1")
		for k, v := range headers {
			if v != "" {
				req.Header.Set(k, v)
			}
		}

		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, errRedirect) {
				return nil, fmt.Errorf("POST %s: %w", redact.URL(url), errRedirect)
			}
			// Go's error names the request URL, which may carry a key.
			lastErr = redact.Error(err)
			if attempt == maxRetries {
				break
			}
			if waitErr := sleepCtx(ctx, backoffDuration(attempt, "")); waitErr != nil {
				return nil, waitErr
			}
			continue
		}

		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr == nil && len(respBody) > maxResponseBytes {
			return nil, fmt.Errorf("judge response larger than 4 MiB; refusing")
		}
		if readErr != nil {
			lastErr = readErr
			if attempt == maxRetries {
				break
			}
			if waitErr := sleepCtx(ctx, backoffDuration(attempt, "")); waitErr != nil {
				return nil, waitErr
			}
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return respBody, nil
		}

		retryable := resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode == 529 || (resp.StatusCode >= 500 && resp.StatusCode <= 599)
		lastErr = &httpStatusError{status: resp.StatusCode, detail: errorMessage(respBody)}
		if !retryable || attempt == maxRetries {
			return nil, lastErr
		}
		if waitErr := sleepCtx(ctx, backoffDuration(attempt, resp.Header.Get("Retry-After"))); waitErr != nil {
			return nil, waitErr
		}
	}
	return nil, fmt.Errorf("upstream failed after %d retries: %w", maxRetries, lastErr)
}

type httpStatusError struct {
	status int
	detail string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d%s", e.status, e.detail)
}

// maxResponseBytes caps a judge reply; a larger one is refused, never truncated.
const maxResponseBytes = 4 << 20

const maxErrorMessageRunes = 200

// errorMessage is the safe part of an error reply: a short, single-line
// message (and optional error code) with URLs, query parameters, userinfo,
// emails, and control characters sanitized, and long messages truncated
// rather than discarded. The rest of the body, which may echo the request
// or untrusted model output, is never shown.
func errorMessage(body []byte) string {
	var v struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	msg := v.Message
	code := ""
	var s string
	var o struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	if json.Unmarshal(v.Error, &s) == nil {
		msg = s
	} else if json.Unmarshal(v.Error, &o) == nil {
		if o.Message != "" {
			msg = o.Message
		}
		code = strings.TrimSpace(o.Code)
	}
	msg = sanitizeErrorText(msg)
	if code != "" {
		code = sanitizeErrorText(code)
		if msg == "" {
			msg = code
		} else if !strings.Contains(strings.ToLower(msg), strings.ToLower(code)) && len(code) <= 48 && !strings.ContainsAny(code, " \t") {
			msg = code + ": " + msg
		}
	}
	if msg == "" {
		return ""
	}
	if rs := []rune(msg); len(rs) > maxErrorMessageRunes {
		msg = strings.TrimSpace(string(rs[:maxErrorMessageRunes])) + "..."
	}
	return ": " + msg
}

func sanitizeErrorText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return ' '
		}
		if r < 0x20 || r == 0x7F || (r >= 0x80 && r <= 0x9F) {
			return -1
		}
		return r
	}, s)
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	for i, tok := range fields {
		fields[i] = sanitizeErrorToken(tok)
	}
	return strings.Join(fields, " ")
}

func sanitizeErrorToken(tok string) string {
	if strings.Contains(tok, "://") {
		return redact.URL(tok)
	}
	if strings.Contains(tok, "@") {
		return "[redacted]"
	}
	if idx := strings.IndexByte(tok, '?'); idx >= 0 && idx < len(tok)-1 {
		return tok[:idx] + "?…"
	}
	return tok
}

func backoffDuration(attempt int, retryAfter string) time.Duration {
	if retryAfter != "" {
		if secs, err := strconv.ParseFloat(strings.TrimSpace(retryAfter), 64); err == nil && secs > 0 && !math.IsNaN(secs) {
			if secs > 30 {
				return 30 * time.Second
			}
			return time.Duration(secs * float64(time.Second))
		}
		if t, err := http.ParseTime(retryAfter); err == nil {
			if d := time.Until(t); d > 0 {
				if d > 30*time.Second {
					d = 30 * time.Second
				}
				return d
			}
		}
	}
	// Full-jitter exponential backoff: base 250ms, cap 10s
	base := 250 * time.Millisecond << min(attempt, 6)
	if base > 10*time.Second {
		base = 10 * time.Second
	}
	return time.Duration(randRatio()*0.5*float64(base)) + base/2
}

func randRatio() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return float64(binary.LittleEndian.Uint64(b[:])>>11) / (1 << 53)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
