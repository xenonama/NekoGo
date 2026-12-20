package main

// tor_bridge_refresh.go — refresh the Tor bridge list over HTTPS
// (feature 19). Fetches obfs4/snowflake lines from BridgeDB's Moat
// endpoint and any user-configured https sources, validates each line
// with the same bridge parser the standalone daemon uses, caches the
// usable pool with a TTL, and reports the source and age to the UI.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	torBridgeMoatURL        = "https://bridges.torproject.org/moat/circumvention/request"
	torBridgeCacheFile      = "tor-bridge-cache.json"
	torBridgeCacheTTL       = 6 * time.Hour
	torBridgeFetchTimeout   = 20 * time.Second
	torBridgeMaxLines       = 200
	torBridgeMaxResponse    = 1 << 20
	torBridgeRefreshVersion = "0.1.0"
)

// TorBridgeSourceResult describes what one source contributed.
type TorBridgeSourceResult struct {
	URL       string `json:"url"`
	FetchedAt string `json:"fetchedAt,omitempty"`
	Lines     int    `json:"lines"`
	Error     string `json:"error,omitempty"`
}

// TorBridgeRefreshResult is the cache state returned to the UI.
type TorBridgeRefreshResult struct {
	FromCache  bool                    `json:"fromCache"`
	FetchedAt  string                  `json:"fetchedAt,omitempty"`
	AgeSeconds int                     `json:"ageSeconds"`
	TTLSeconds int                     `json:"ttlSeconds"`
	ExpiresAt  string                  `json:"expiresAt,omitempty"`
	Lines      []string                `json:"lines"`
	Obfs4      int                     `json:"obfs4"`
	Snowflake  int                     `json:"snowflake"`
	Sources    []TorBridgeSourceResult `json:"sources,omitempty"`
}

type torBridgeCache struct {
	FetchedAt string                  `json:"fetchedAt"`
	Lines     []string                `json:"lines"`
	Sources   []TorBridgeSourceResult `json:"sources,omitempty"`
}

// Test seams.
var (
	torBridgeHTTPClient = &http.Client{Timeout: torBridgeFetchTimeout}
	torBridgeNow        = time.Now
	torBridgeMoat       = torBridgeMoatURL
)

func torBridgeCachePath(a *App) string {
	dir := a.store.Dir()
	if dir == "" {
		dir = filepath.Dir(a.store.path)
	}
	return filepath.Join(dir, torBridgeCacheFile)
}

func loadTorBridgeCache(path string) (torBridgeCache, bool) {
	var c torBridgeCache
	data, err := os.ReadFile(path)
	if err != nil {
		return c, false
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return torBridgeCache{}, false
	}
	if c.FetchedAt == "" {
		return torBridgeCache{}, false
	}
	return c, true
}

func saveTorBridgeCache(path string, c torBridgeCache) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func torBridgeResultFromCache(c torBridgeCache, now time.Time) TorBridgeRefreshResult {
	res := TorBridgeRefreshResult{
		TTLSeconds: int(torBridgeCacheTTL / time.Second),
		Lines:      cloneSlice(c.Lines),
		Sources:    cloneSlice(c.Sources),
		FetchedAt:  c.FetchedAt,
	}
	for _, line := range c.Lines {
		switch torBridgeLineTransport(line) {
		case "obfs4":
			res.Obfs4++
		case "snowflake":
			res.Snowflake++
		}
	}
	if fetched, err := time.Parse(time.RFC3339, c.FetchedAt); err == nil {
		age := now.Sub(fetched)
		if age < 0 {
			age = 0
		}
		res.AgeSeconds = int(age / time.Second)
		res.ExpiresAt = fetched.Add(torBridgeCacheTTL).UTC().Format(time.RFC3339)
	}
	return res
}

func torBridgeLineTransport(line string) string {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(fields[0])
}

// TorBridgeStatus returns the cached bridge pool and its age without
// fetching anything.
func (a *App) TorBridgeStatus() (TorBridgeRefreshResult, error) {
	if a == nil || a.store == nil {
		return TorBridgeRefreshResult{TTLSeconds: int(torBridgeCacheTTL / time.Second)}, nil
	}
	c, ok := loadTorBridgeCache(torBridgeCachePath(a))
	if !ok {
		return TorBridgeRefreshResult{TTLSeconds: int(torBridgeCacheTTL / time.Second)}, nil
	}
	return torBridgeResultFromCache(c, torBridgeNow()), nil
}

// TorBridgeRefresh fetches a fresh bridge pool unless [force] is false
// and the cache is still inside its TTL. Fetch errors from one source
// do not discard results from another; if nothing usable was fetched
// at all the cached pool is kept and the error is returned.
func (a *App) TorBridgeRefresh(force bool) (TorBridgeRefreshResult, error) {
	if a == nil || a.store == nil {
		return TorBridgeRefreshResult{}, fmt.Errorf("app is not configured")
	}
	path := torBridgeCachePath(a)
	now := torBridgeNow()
	if c, ok := loadTorBridgeCache(path); ok && !force {
		res := torBridgeResultFromCache(c, now)
		if time.Duration(res.AgeSeconds)*time.Second < torBridgeCacheTTL {
			res.FromCache = true
			return res, nil
		}
	}

	s := a.store.GetSettings()
	lines, sources, err := fetchTorBridges(s.TorBridgeSources, now)
	if err != nil && len(lines) == 0 {
		return TorBridgeRefreshResult{}, err
	}
	if len(lines) == 0 {
		return TorBridgeRefreshResult{}, fmt.Errorf("no usable obfs4 or snowflake bridge lines were found")
	}
	cache := torBridgeCache{
		FetchedAt: now.UTC().Format(time.RFC3339),
		Lines:     lines,
		Sources:   sources,
	}
	if err := saveTorBridgeCache(path, cache); err != nil {
		return TorBridgeRefreshResult{}, fmt.Errorf("save bridge cache: %w", err)
	}
	res := torBridgeResultFromCache(cache, now)
	if err != nil {
		a.emitLog("tor-bridges", "warn", err.Error())
	}
	a.emitLog("tor-bridges", "info", fmt.Sprintf("refreshed %d bridge lines (%d obfs4, %d snowflake)", len(lines), res.Obfs4, res.Snowflake))
	return res, nil
}

// ApplyTorBridges saves the selected lines as the user's own Tor bridge
// list and switches the chain to Bridges=own. Only lines the daemon
// parser accepts (obfs4/snowflake) are saved.
func (a *App) ApplyTorBridges(lines []string) error {
	if a == nil || a.store == nil {
		return fmt.Errorf("app is not configured")
	}
	var kept []string
	seen := map[string]bool{}
	for _, raw := range lines {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "Bridge "))
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || seen[line] {
			continue
		}
		transport, why := torBridgeReason(line)
		if why != "" || (transport != "obfs4" && transport != "snowflake") {
			continue
		}
		seen[line] = true
		kept = append(kept, line)
	}
	if len(kept) == 0 {
		return fmt.Errorf("no usable obfs4 or snowflake bridge lines to apply")
	}
	s := a.store.GetSettings()
	s.ChainTorBridges = "own"
	s.ChainTorBridgeLines = strings.Join(kept, "\n")
	if err := normalizeChainTor(&s); err != nil {
		return err
	}
	if err := a.store.SaveSettings(s); err != nil {
		return err
	}
	a.emitLog("tor-bridges", "info", fmt.Sprintf("applied %d bridge line(s) to the chain's Tor settings", len(kept)))
	return nil
}

// fetchTorBridges queries the built-in Moat endpoint and configured
// sources, returning validated, deduplicated lines and per-source info.
func fetchTorBridges(extraSources []string, now time.Time) ([]string, []TorBridgeSourceResult, error) {
	var sources []TorBridgeSourceResult
	var candidates []string
	var firstErr error

	moatLines, src, err := fetchTorBridgeMoat(now)
	sources = append(sources, src)
	if err != nil && firstErr == nil {
		firstErr = err
	}
	candidates = append(candidates, moatLines...)

	for _, u := range extraSources {
		lines, src := fetchTorBridgeTextSource(u, now)
		sources = append(sources, src)
		if src.Error != "" {
			if firstErr == nil {
				firstErr = fmt.Errorf("bridge source %s: %s", u, src.Error)
			}
			continue
		}
		candidates = append(candidates, lines...)
	}

	usable, rejected := validateTorBridgeCandidates(candidates)
	if len(usable) == 0 {
		if firstErr != nil {
			return nil, sources, fmt.Errorf("bridge refresh failed: %v", firstErr)
		}
		return nil, sources, fmt.Errorf("no source returned usable obfs4 or snowflake bridge lines (%d candidate lines rejected)", rejected)
	}
	return usable, sources, nil
}

// validateTorBridgeCandidates normalizes and filters fetched lines using
// the daemon's bridge parser. Only obfs4 and snowflake lines with the
// required options survive; duplicates keep first-seen order.
func validateTorBridgeCandidates(raw []string) ([]string, int) {
	var out []string
	seen := map[string]bool{}
	rejected := 0
	for _, cand := range raw {
		line := strings.TrimSpace(cand)
		line = strings.TrimPrefix(line, "Bridge ")
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		transport, why := torBridgeReason(line)
		if why != "" || (transport != "obfs4" && transport != "snowflake") {
			rejected++
			continue
		}
		fields := strings.Fields(line)
		if transport == "obfs4" && torLineOption(fields, "cert=") == "" {
			rejected++
			continue
		}
		key := strings.ToLower(transport) + "|" + fields[1] + "|" + strings.ToLower(fields[2])
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, line)
		if len(out) >= torBridgeMaxLines {
			break
		}
	}
	return out, rejected
}

func fetchTorBridgeMoat(now time.Time) ([]string, TorBridgeSourceResult, error) {
	src := TorBridgeSourceResult{URL: torBridgeMoat}
	body := map[string]any{
		"data": map[string]any{
			"version":              torBridgeRefreshVersion,
			"type":                 "client",
			"supported_transports": []string{"obfs4", "snowflake"},
		},
	}
	payload, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), torBridgeFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, torBridgeMoat, bytes.NewReader(payload))
	if err != nil {
		src.Error = err.Error()
		return nil, src, err
	}
	req.Header.Set("Content-Type", "application/vnd.api+json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "NekoGo")
	resp, err := torBridgeHTTPClient.Do(req)
	if err != nil {
		src.Error = err.Error()
		return nil, src, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, torBridgeMaxResponse))
	if err != nil {
		src.Error = err.Error()
		return nil, src, err
	}
	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("Moat answered HTTP %d", resp.StatusCode)
		src.Error = err.Error()
		return nil, src, err
	}
	src.FetchedAt = now.UTC().Format(time.RFC3339)
	lines, perr := parseMoatResponse(data)
	if perr != nil {
		// Some mirrors/proxies answer Moat with plain bridge text.
		if plain, _ := parseBridgeText(string(data)); len(plain) > 0 {
			lines = plain
		} else {
			src.Error = perr.Error()
			return nil, src, perr
		}
	}
	src.Lines = len(lines)
	return lines, src, nil
}

func fetchTorBridgeTextSource(rawURL string, now time.Time) ([]string, TorBridgeSourceResult) {
	src := TorBridgeSourceResult{URL: rawURL}
	parsed, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" {
		src.Error = "not an https:// URL"
		return nil, src
	}
	ctx, cancel := context.WithTimeout(context.Background(), torBridgeFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		src.Error = err.Error()
		return nil, src
	}
	req.Header.Set("User-Agent", "NekoGo")
	resp, err := torBridgeHTTPClient.Do(req)
	if err != nil {
		src.Error = err.Error()
		return nil, src
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		src.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return nil, src
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, torBridgeMaxResponse))
	if err != nil {
		src.Error = err.Error()
		return nil, src
	}
	src.FetchedAt = now.UTC().Format(time.RFC3339)
	lines, _ := parseBridgeText(string(data))
	src.Lines = len(lines)
	return lines, src
}

// parseBridgeText extracts candidate bridge lines from plain text, JSON
// string arrays, or a downloaded file.
func parseBridgeText(text string) ([]string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "[") {
		var list []string
		if err := json.Unmarshal([]byte(trimmed), &list); err == nil {
			return list, nil
		}
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// HTML-wrapped pages: strip tags around bridge lines.
		if strings.Contains(line, "<") && strings.Contains(line, ">") {
			line = stripHTMLTags(line)
			line = strings.TrimSpace(line)
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "Bridge ") || strings.HasPrefix(strings.ToLower(line), "obfs4 ") ||
			strings.HasPrefix(strings.ToLower(line), "snowflake ") || strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out, nil
}

func stripHTMLTags(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
			b.WriteByte(' ')
		case !inTag:
			b.WriteRune(r)
		}
	}
	out := b.String()
	out = strings.ReplaceAll(out, "&amp;", "&")
	out = strings.ReplaceAll(out, "&lt;", "<")
	out = strings.ReplaceAll(out, "&gt;", ">")
	out = strings.ReplaceAll(out, "&quot;", "\"")
	return out
}

// parseMoatResponse reads Moat's JSON API. Supported shapes:
//   - {"data":[{transport, ip, port, fingerprint, args:{...}}]}
//   - {"data":"obfs4 ...\n"} (a string of bridge lines)
//   - a bare array of bridge objects
//   - a plain {"bridges":[...]} list
func parseMoatResponse(data []byte) ([]string, error) {
	var root any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("Moat response is not JSON")
	}
	var candidates []string
	var collect func(v any)
	collect = func(v any) {
		switch t := v.(type) {
		case string:
			if lines, _ := parseBridgeText(t); len(lines) > 0 {
				candidates = append(candidates, lines...)
			}
		case []any:
			for _, item := range t {
				collect(item)
			}
		case map[string]any:
			if tr, _ := t["transport"].(string); tr != "" {
				candidates = append(candidates, bridgeLineFromMoatObject(tr, t))
				return
			}
			for _, key := range []string{"bridges", "data", "lines", "items"} {
				if sub, ok := t[key]; ok {
					collect(sub)
				}
			}
		}
	}
	collect(root)
	var out []string
	for _, c := range candidates {
		if strings.TrimSpace(c) != "" {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("Moat response carried no bridge lines")
	}
	return out, nil
}

func bridgeLineFromMoatObject(transport string, obj map[string]any) string {
	str := func(key string) string {
		v, _ := obj[key].(string)
		return strings.TrimSpace(v)
	}
	ip := str("ip")
	port := ""
	switch p := obj["port"].(type) {
	case string:
		port = strings.TrimSpace(p)
	case json.Number:
		port = p.String()
	case float64:
		port = fmt.Sprintf("%.0f", p)
	}
	fp := str("fingerprint")
	if ip == "" || port == "" || fp == "" {
		return ""
	}
	line := strings.ToLower(transport) + " " + ip + ":" + port + " " + fp
	// Snowflake's address is a fixed placeholder in BridgeDB output;
	// keep ip:port as delivered. Append transport options.
	args, _ := obj["args"].(map[string]any)
	var keys []string
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.ContainsAny(k, " \t\r\n=") {
			continue
		}
		val := fmt.Sprint(args[k])
		val = strings.Join(strings.Fields(val), "")
		if val == "" || strings.ContainsAny(val, "\r\n\t ") {
			continue
		}
		// Moat calls the snowflake broker option "url" and fronts "fronts";
		// obfs4's cert, iat-mode, etc. pass through unchanged.
		line += " " + strings.ToLower(k) + "=" + val
	}
	return line
}
