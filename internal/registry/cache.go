package registry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type cacheEntry[T any] struct {
	val    T
	expiry time.Time
}

type ttlCache[T any] struct {
	mu      sync.Mutex
	maxSize int
	items   map[string]cacheEntry[T]
	hits    int64
	misses  int64
}

func newTTLCache[T any](maxSize int) *ttlCache[T] {
	return &ttlCache[T]{
		maxSize: maxSize,
		items:   make(map[string]cacheEntry[T]),
	}
}

func (c *ttlCache[T]) Get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.items[key]
	if !ok {
		atomic.AddInt64(&c.misses, 1)
		var zero T
		return zero, false
	}
	if time.Now().After(ent.expiry) {
		delete(c.items, key)
		atomic.AddInt64(&c.misses, 1)
		var zero T
		return zero, false
	}
	atomic.AddInt64(&c.hits, 1)
	return ent.val, true
}

func (c *ttlCache[T]) Set(key string, val T, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.items) >= c.maxSize {
		for k, v := range c.items {
			if now.After(v.expiry) {
				delete(c.items, k)
			}
		}
		if len(c.items) >= c.maxSize {
			evicted := 0
			for k := range c.items {
				delete(c.items, k)
				evicted++
				if evicted >= c.maxSize/4 {
					break
				}
			}
		}
	}
	c.items[key] = cacheEntry[T]{val: val, expiry: now.Add(ttl)}
}

func (c *ttlCache[T]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[string]cacheEntry[T])
}

func (c *ttlCache[T]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

var (
	inspectCache   = newTTLCache[*InspectResult](256)
	tagsCache      = newTTLCache[[]TagItem](128)
	rateLimitCache = newTTLCache[*DockerHubRateLimit](4)

	dockerCfgMu  sync.RWMutex
	dockerCfgDir string
)

type CacheMetrics struct {
	InspectEntries int   `json:"inspect_entries"`
	TagsEntries    int   `json:"tags_entries"`
	TotalHits      int64 `json:"total_hits"`
	TotalMisses    int64 `json:"total_misses"`
}

func GetCacheMetrics() CacheMetrics {
	return CacheMetrics{
		InspectEntries: inspectCache.Len(),
		TagsEntries:    tagsCache.Len(),
		TotalHits:      atomic.LoadInt64(&inspectCache.hits) + atomic.LoadInt64(&tagsCache.hits),
		TotalMisses:    atomic.LoadInt64(&inspectCache.misses) + atomic.LoadInt64(&tagsCache.misses),
	}
}

func ClearAllCaches() {
	inspectCache.Clear()
	tagsCache.Clear()
	rateLimitCache.Clear()
}

func GetCachedInspectSize(image, platform string) int64 {
	norm := NormalizeImageRef(strings.TrimSpace(image))
	if norm == "" {
		return 0
	}
	if res, ok := inspectCache.Get(norm + "|" + strings.TrimSpace(platform)); ok && res != nil {
		return res.SizeBytes
	}
	if platform != "" {
		if res, ok := inspectCache.Get(norm + "|"); ok && res != nil && (res.Platform == platform || !res.IsMultiArch) {
			return res.SizeBytes
		}
	}
	return 0
}

// DockerAuthEntry represents one upstream registry credential written to isolated DOCKER_CONFIG/config.json.
type DockerAuthEntry struct {
	Host     string
	Username string
	Secret   string
}

// SyncDockerConfig atomically writes an isolated 0600 Docker config.json used by crane via DOCKER_CONFIG.
func SyncDockerConfig(dir string, entries []DockerAuthEntry) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	type authObj struct {
		Auth string `json:"auth"`
	}
	payload := struct {
		Auths map[string]authObj `json:"auths"`
	}{
		Auths: make(map[string]authObj),
	}
	for _, e := range entries {
		h := strings.TrimSpace(e.Host)
		if h == "" || e.Username == "" || e.Secret == "" {
			continue
		}
		enc := base64.StdEncoding.EncodeToString([]byte(e.Username + ":" + e.Secret))
		payload.Auths[h] = authObj{Auth: enc}
		if strings.EqualFold(h, "index.docker.io") {
			payload.Auths["https://index.docker.io/v1/"] = authObj{Auth: enc}
			payload.Auths["registry-1.docker.io"] = authObj{Auth: enc}
		}
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := filepath.Join(dir, "config.json.tmp")
	finalPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return err
	}

	dockerCfgMu.Lock()
	dockerCfgDir = dir
	dockerCfgMu.Unlock()

	ClearAllCaches()
	return nil
}

// CraneEnv returns process environment with DOCKER_CONFIG injected when configured.
func CraneEnv() []string {
	dockerCfgMu.RLock()
	dir := dockerCfgDir
	dockerCfgMu.RUnlock()
	env := os.Environ()
	if dir != "" {
		env = append(env, "DOCKER_CONFIG="+dir)
	}
	return env
}

type DockerHubRateLimit struct {
	Limit         int       `json:"limit"`
	Remaining     int       `json:"remaining"`
	WindowSec     int       `json:"window_sec"`
	Source        string    `json:"source"`
	Authenticated bool      `json:"authenticated"`
	CheckedAt     time.Time `json:"checked_at"`
	Error         string    `json:"error,omitempty"`
}

// GetDockerHubRateLimit probes Docker Hub pull rate-limit headers (cached 60s).
func GetDockerHubRateLimit(ctx context.Context, username, secret string, forceRefresh bool) *DockerHubRateLimit {
	cacheKey := "anon"
	if username != "" && secret != "" {
		cacheKey = "auth:" + username
	}
	if !forceRefresh {
		if cached, ok := rateLimitCache.Get(cacheKey); ok && cached != nil {
			cp := *cached
			return &cp
		}
	}

	res := &DockerHubRateLimit{
		Authenticated: username != "" && secret != "",
		CheckedAt:     time.Now(),
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}

	tokReq, err := http.NewRequestWithContext(
		reqCtx,
		http.MethodGet,
		"https://auth.docker.io/token?service=registry.docker.io&scope=repository:ratelimitpreview/test:pull",
		nil,
	)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if username != "" && secret != "" {
		tokReq.SetBasicAuth(username, secret)
	}
	tokResp, err := client.Do(tokReq)
	if err != nil {
		res.Error = "获取 Docker Hub 令牌失败: " + err.Error()
		return res
	}
	defer tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusOK {
		res.Error = fmt.Sprintf("Docker Hub 认证返回 HTTP %d", tokResp.StatusCode)
		return res
	}
	var tokBody struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(tokResp.Body).Decode(&tokBody); err != nil || tokBody.Token == "" {
		res.Error = "解析 Docker Hub 令牌失败"
		return res
	}

	headReq, err := http.NewRequestWithContext(
		reqCtx,
		http.MethodHead,
		"https://registry-1.docker.io/v2/ratelimitpreview/test/manifests/latest",
		nil,
	)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	headReq.Header.Set("Authorization", "Bearer "+tokBody.Token)
	headResp, err := client.Do(headReq)
	if err != nil {
		res.Error = "探测 Docker Hub 限额失败: " + err.Error()
		return res
	}
	defer headResp.Body.Close()

	res.Source = headResp.Header.Get("Docker-Ratelimit-Source")
	lim, win := parseRateLimitHeader(headResp.Header.Get("RateLimit-Limit"))
	rem, win2 := parseRateLimitHeader(headResp.Header.Get("RateLimit-Remaining"))
	res.Limit = lim
	res.Remaining = rem
	if win > 0 {
		res.WindowSec = win
	} else {
		res.WindowSec = win2
	}
	if res.Limit == 0 && headResp.StatusCode == http.StatusOK {
		// Paid Docker Hub accounts often omit rate-limit headers (unlimited)
		res.Limit = -1
		res.Remaining = -1
	}

	rateLimitCache.Set(cacheKey, res, 60*time.Second)
	cp := *res
	return &cp
}

func parseRateLimitHeader(v string) (int, int) {
	if v == "" {
		return 0, 0
	}
	parts := strings.Split(v, ";")
	val, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
	win := 0
	for _, p := range parts[1:] {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, "w=") {
			win, _ = strconv.Atoi(strings.TrimPrefix(p, "w="))
		}
	}
	return val, win
}
