package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Strict OCI image reference whitelist: prevents any shell/flag injection.
// Allows registry host[:port]/repo/name[:tag][@sha256:digest]
var (
	imageRefRe = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9.-]{0,120}(:[0-9]{1,5})?/)?[a-zA-Z0-9][a-zA-Z0-9._/-]{0,220}(:[a-zA-Z0-9._-]{1,128})?(@sha256:[a-fA-F0-9]{64})?$`)
	platformRe = regexp.MustCompile(`^[a-zA-Z0-9]+/[a-zA-Z0-9._-]+(/[a-zA-Z0-9._-]+)?$`)
	semverRe   = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:[.-](.*))?$`)
)

type SearchItem struct {
	Name        string `json:"Name"`
	Description string `json:"Description"`
	StarCount   string `json:"StarCount"`
	IsOfficial  string `json:"IsOfficial"`
	Registry    string `json:"Registry"`
	DirectRef   bool   `json:"DirectRef"`
}

type TagItem struct {
	Name        string `json:"Name"`
	Tag         string `json:"Tag"`
	Description string `json:"Description"`
}

type LayerInfo struct {
	Digest    string  `json:"digest"`
	SizeBytes int64   `json:"size_bytes"`
	SizeHuman string  `json:"size_human"`
	Percent   float64 `json:"percent"`
}

type InspectResult struct {
	Image        string      `json:"image"`
	Platform     string      `json:"platform"`
	MediaType    string      `json:"media_type"`
	Digest       string      `json:"digest"`
	LayerCount   int         `json:"layer_count"`
	SizeBytes    int64       `json:"size_bytes"`
	SizeHuman    string      `json:"size_human"`
	Platforms    []string    `json:"platforms"`
	IsMultiArch  bool        `json:"is_multi_arch"`
	Created      string      `json:"created,omitempty"`
	Entrypoint   []string    `json:"entrypoint,omitempty"`
	Cmd          []string    `json:"cmd,omitempty"`
	ExposedPorts []string    `json:"exposed_ports,omitempty"`
	Env          []string    `json:"env,omitempty"`
	WorkingDir   string      `json:"working_dir,omitempty"`
	Volumes      []string    `json:"volumes,omitempty"`
	User         string      `json:"user,omitempty"`
	Layers       []LayerInfo `json:"layers,omitempty"`
	FromCache    bool        `json:"from_cache"`
}

func ValidateImageRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("镜像名称不能为空")
	}
	if strings.HasPrefix(ref, "-") || strings.Contains(ref, "..") || strings.ContainsAny(ref, " \t\r\n'\"`$&;|<>\\()[]{}") {
		return "", errors.New("镜像名称包含非法字符")
	}
	if !imageRefRe.MatchString(ref) {
		return "", errors.New("镜像名称格式不合法，示例: nginx:1.27 或 registry.k8s.io/pause:3.9")
	}
	return ref, nil
}

func ValidatePlatform(platform string) (string, error) {
	platform = strings.TrimSpace(platform)
	if platform == "" {
		return "", nil
	}
	if strings.HasPrefix(platform, "-") || !platformRe.MatchString(platform) {
		return "", errors.New("目标架构格式不合法，示例: linux/amd64")
	}
	return platform, nil
}

// HasCustomRegistry detects refs like ghcr.io/..., registry.k8s.io/..., quay.io/..., gcr.io/..., localhost:5000/...
func HasCustomRegistry(ref string) bool {
	parts := strings.SplitN(ref, "/", 2)
	if len(parts) < 2 {
		return false
	}
	first := parts[0]
	return strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost"
}

// StripTag removes :tag or @digest from a repo reference while preserving registry port.
func StripTag(ref string) string {
	if idx := strings.Index(ref, "@"); idx > 0 {
		ref = ref[:idx]
	}
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		return ref[:lastColon]
	}
	return ref
}

// NormalizeImageRef appends :latest when an image reference has neither an explicit tag nor a @digest.
func NormalizeImageRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.Contains(ref, "@") {
		return ref
	}
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		return ref
	}
	return ref + ":latest"
}

func Search(ctx context.Context, query string) ([]SearchItem, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("检索关键字不能为空")
	}

	// If user typed a custom registry (ghcr.io/..., registry.k8s.io/..., quay.io/...) or an explicit tag,
	// return direct actionable item so multi-registry images work smoothly.
	if HasCustomRegistry(query) || strings.Contains(query, ":") {
		cleanRef, err := ValidateImageRef(query)
		if err != nil {
			return nil, err
		}
		repoOnly := StripTag(cleanRef)
		regHost := "Docker Hub"
		if HasCustomRegistry(cleanRef) {
			regHost = strings.SplitN(cleanRef, "/", 2)[0]
		}
		return []SearchItem{
			{
				Name:        repoOnly,
				Description: fmt.Sprintf("直连镜像仓库 (%s)，可点击查版本或直接下载 %s", regHost, cleanRef),
				StarCount:   "-",
				IsOfficial:  "",
				Registry:    regHost,
				DirectRef:   true,
			},
		}, nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	apiURL := fmt.Sprintf("https://hub.docker.com/v2/search/repositories?query=%s&page_size=20", url.QueryEscape(query))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "container-image-downloader/2.0")

	resp, err := (&http.Client{Timeout: 12 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("检索 Docker Hub 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Docker Hub 返回状态码 HTTP %d", resp.StatusCode)
	}

	var hubResp struct {
		Results []struct {
			RepoName         string `json:"repo_name"`
			ShortDescription string `json:"short_description"`
			StarCount        int    `json:"star_count"`
			IsOfficial       bool   `json:"is_official"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&hubResp); err != nil {
		return nil, fmt.Errorf("解析 Docker Hub 响应失败: %w", err)
	}

	results := make([]SearchItem, 0, len(hubResp.Results))
	for _, item := range hubResp.Results {
		off := ""
		if item.IsOfficial {
			off = "[OK]"
		}
		results = append(results, SearchItem{
			Name:        item.RepoName,
			Description: item.ShortDescription,
			StarCount:   fmt.Sprintf("%d", item.StarCount),
			IsOfficial:  off,
			Registry:    "Docker Hub",
		})
	}
	return results, nil
}

func ListTags(ctx context.Context, image string) ([]TagItem, error) {
	clean, err := ValidateImageRef(image)
	if err != nil {
		return nil, err
	}
	repo := StripTag(clean)

	if cached, ok := tagsCache.Get(repo); ok {
		out := make([]TagItem, len(cached))
		copy(out, cached)
		return out, nil
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	// Zero-shell direct exec with isolated DOCKER_CONFIG env
	out, err := runCrane(cmdCtx, "ls", repo)
	if err != nil {
		return nil, fmt.Errorf("获取标签失败: %s", compactCraneError(string(out), err))
	}

	rawLines := strings.Split(strings.TrimSpace(string(out)), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasSuffix(l, ".sig") && !strings.HasSuffix(l, ".att") {
			lines = append(lines, l)
		}
	}

	SortTags(lines)

	limit := 150
	if len(lines) < limit {
		limit = len(lines)
	}
	res := make([]TagItem, 0, limit)
	for i := 0; i < limit; i++ {
		tag := lines[i]
		desc := ""
		if tag == "latest" {
			desc = "最新默认标签"
		}
		res = append(res, TagItem{
			Name:        fmt.Sprintf("%s:%s", repo, tag),
			Tag:         tag,
			Description: desc,
		})
	}
	tagsCache.Set(repo, res, 3*time.Minute)
	return res, nil
}

type parsedTagKey struct {
	tier      int // 0=latest, 1=semver, 2=named-stable, 3=other
	major     int
	minor     int
	patch     int
	hasMinor  bool
	hasPatch  bool
	suffixPri int // lower is better: 0=plain, 1=alpine, 2=slim, 3=other
	suffix    string
	raw       string
}

func parseTagKey(tag string) parsedTagKey {
	low := strings.ToLower(tag)
	if low == "latest" {
		return parsedTagKey{tier: 0, raw: tag}
	}
	if m := semverRe.FindStringSubmatch(tag); m != nil {
		maj, _ := strconv.Atoi(m[1])
		min := -1
		pat := -1
		hasMin := m[2] != ""
		hasPat := m[3] != ""
		if hasMin {
			min, _ = strconv.Atoi(m[2])
		}
		if hasPat {
			pat, _ = strconv.Atoi(m[3])
		}
		suf := strings.ToLower(m[4])
		sp := 3
		switch {
		case suf == "":
			sp = 0
		case suf == "alpine" || strings.HasPrefix(suf, "alpine"):
			sp = 1
		case suf == "slim" || strings.HasPrefix(suf, "slim"):
			sp = 2
		}
		return parsedTagKey{
			tier:      1,
			major:     maj,
			minor:     min,
			patch:     pat,
			hasMinor:  hasMin,
			hasPatch:  hasPat,
			suffixPri: sp,
			suffix:    suf,
			raw:       tag,
		}
	}
	switch low {
	case "stable", "stable-alpine", "stable-slim", "alpine", "slim", "main", "master", "lts", "lts-alpine", "bookworm", "bullseye":
		return parsedTagKey{tier: 2, suffix: low, raw: tag}
	}
	return parsedTagKey{tier: 3, suffix: low, raw: tag}
}

// SortTags orders OCI tags by operational relevance:
// latest first -> semantic versions descending (plain > alpine > slim > other) -> common stable tags -> remaining descending.
func SortTags(tags []string) {
	keys := make([]parsedTagKey, len(tags))
	for i, t := range tags {
		keys[i] = parseTagKey(t)
	}
	idx := make([]int, len(tags))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		ka, kb := keys[idx[a]], keys[idx[b]]
		if ka.tier != kb.tier {
			return ka.tier < kb.tier
		}
		if ka.tier == 1 {
			if ka.major != kb.major {
				return ka.major > kb.major
			}
			if ka.minor != kb.minor {
				return ka.minor > kb.minor
			}
			if ka.patch != kb.patch {
				return ka.patch > kb.patch
			}
			if ka.suffixPri != kb.suffixPri {
				return ka.suffixPri < kb.suffixPri
			}
			return ka.suffix < kb.suffix
		}
		if ka.tier == 2 {
			return ka.suffix < kb.suffix
		}
		return ka.raw > kb.raw
	})
	sorted := make([]string, len(tags))
	for i, origIdx := range idx {
		sorted[i] = tags[origIdx]
	}
	copy(tags, sorted)
}

type ociManifestDoc struct {
	MediaType string `json:"mediaType"`
	Config    struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"config"`
	Layers []struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"layers"`
	Manifests []struct {
		Digest   string `json:"digest"`
		Size     int64  `json:"size"`
		Platform *struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
			Variant      string `json:"variant"`
		} `json:"platform"`
	} `json:"manifests"`
}

type ociImageConfigDoc struct {
	Created string `json:"created"`
	Config  struct {
		User         string              `json:"User"`
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
		Env          []string            `json:"Env"`
		Entrypoint   []string            `json:"Entrypoint"`
		Cmd          []string            `json:"Cmd"`
		Volumes      map[string]struct{} `json:"Volumes"`
		WorkingDir   string              `json:"WorkingDir"`
	} `json:"config"`
}

// InspectManifest queries remote OCI manifest/index and image runtime config via crane (zero-shell, cached 5m)
// to report supported platforms, layer breakdown, exact compressed size, and runtime metadata before downloading.
func InspectManifest(ctx context.Context, image, platform string) (*InspectResult, error) {
	cleanImg, err := ValidateImageRef(image)
	if err != nil {
		return nil, err
	}
	cleanPlat, err := ValidatePlatform(platform)
	if err != nil {
		return nil, err
	}

	normImg := NormalizeImageRef(cleanImg)
	cacheKey := normImg + "|" + cleanPlat
	if cached, ok := inspectCache.Get(cacheKey); ok && cached != nil {
		cp := *cached
		cp.Image = cleanImg
		cp.FromCache = true
		return &cp, nil
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	// Step 1: Fetch top-level manifest (or index) without platform filter to discover all available architectures
	rawTop, err := runCrane(cmdCtx, "manifest", cleanImg)
	if err != nil {
		return nil, fmt.Errorf("镜像不存在或无法访问: %s", compactCraneError(string(rawTop), err))
	}

	var topDoc ociManifestDoc
	if err := json.Unmarshal(rawTop, &topDoc); err != nil {
		return nil, fmt.Errorf("解析镜像清单失败: %w", err)
	}

	// Compute top-level OCI manifest digest locally without an extra upstream crane digest request
	sum := sha256.Sum256(rawTop)
	res := &InspectResult{
		Image:     cleanImg,
		Platform:  cleanPlat,
		MediaType: topDoc.MediaType,
		Digest:    "sha256:" + hex.EncodeToString(sum[:]),
		Platforms: []string{},
	}

	targetPlat := cleanPlat
	// If multi-arch index, collect valid platforms (skip unknown/attestation entries)
	if len(topDoc.Manifests) > 0 {
		res.IsMultiArch = true
		seen := map[string]bool{}
		for _, m := range topDoc.Manifests {
			if m.Platform == nil || m.Platform.OS == "" || m.Platform.OS == "unknown" || m.Platform.Architecture == "unknown" {
				continue
			}
			p := m.Platform.OS + "/" + m.Platform.Architecture
			if m.Platform.Variant != "" {
				p += "/" + m.Platform.Variant
			}
			if !seen[p] {
				seen[p] = true
				res.Platforms = append(res.Platforms, p)
			}
		}

		if targetPlat == "" {
			// Default probe linux/amd64 if present, else first available platform
			targetPlat = "linux/amd64"
			if !seen[targetPlat] && len(res.Platforms) > 0 {
				targetPlat = res.Platforms[0]
			}
		}
		res.Platform = targetPlat

		rawSub, err := runCrane(cmdCtx, "manifest", "--platform", targetPlat, cleanImg)
		if err != nil {
			return nil, fmt.Errorf("该镜像不支持所选架构 %s: %s", targetPlat, compactCraneError(string(rawSub), err))
		}
		var subDoc ociManifestDoc
		if err := json.Unmarshal(rawSub, &subDoc); err == nil {
			fillSingleManifestStats(res, &subDoc)
		}
	} else {
		fillSingleManifestStats(res, &topDoc)
	}

	// Best-effort OCI image runtime config fetch (EXPOSE, ENV, ENTRYPOINT, CMD, WORKDIR, VOLUME, Created)
	cfgArgs := []string{"config"}
	if targetPlat != "" {
		cfgArgs = append(cfgArgs, "--platform", targetPlat)
	}
	cfgArgs = append(cfgArgs, cleanImg)
	if rawCfg, err := runCrane(cmdCtx, cfgArgs...); err == nil {
		var imgCfg ociImageConfigDoc
		if json.Unmarshal(rawCfg, &imgCfg) == nil {
			fillImageRuntimeConfig(res, &imgCfg)
		}
	}

	res.SizeHuman = FormatBytes(res.SizeBytes)

	// Cache under both requested platform key and resolved platform key (5 min TTL)
	cachedCopy := *res
	inspectCache.Set(cacheKey, &cachedCopy, 5*time.Minute)
	if res.Platform != "" && res.Platform != cleanPlat {
		inspectCache.Set(normImg+"|"+res.Platform, &cachedCopy, 5*time.Minute)
	}
	return res, nil
}

func fillSingleManifestStats(res *InspectResult, doc *ociManifestDoc) {
	res.LayerCount = len(doc.Layers)
	var sum int64 = doc.Config.Size
	for _, l := range doc.Layers {
		sum += l.Size
	}
	res.SizeBytes = sum
	layers := make([]LayerInfo, 0, len(doc.Layers))
	for _, l := range doc.Layers {
		pct := 0.0
		if sum > 0 {
			pct = math.Round((float64(l.Size)*1000.0)/float64(sum)) / 10.0
		}
		layers = append(layers, LayerInfo{
			Digest:    l.Digest,
			SizeBytes: l.Size,
			SizeHuman: FormatBytes(l.Size),
			Percent:   pct,
		})
	}
	res.Layers = layers
}

func fillImageRuntimeConfig(res *InspectResult, cfg *ociImageConfigDoc) {
	res.Created = cfg.Created
	res.Entrypoint = cfg.Config.Entrypoint
	res.Cmd = cfg.Config.Cmd
	res.WorkingDir = cfg.Config.WorkingDir
	res.User = cfg.Config.User
	res.Env = cfg.Config.Env
	if len(cfg.Config.ExposedPorts) > 0 {
		ports := make([]string, 0, len(cfg.Config.ExposedPorts))
		for p := range cfg.Config.ExposedPorts {
			ports = append(ports, p)
		}
		sort.Strings(ports)
		res.ExposedPorts = ports
	}
	if len(cfg.Config.Volumes) > 0 {
		vols := make([]string, 0, len(cfg.Config.Volumes))
		for v := range cfg.Config.Volumes {
			vols = append(vols, v)
		}
		sort.Strings(vols)
		res.Volumes = vols
	}
}

func runCrane(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "crane", args...)
	cmd.Env = CraneEnv()
	return cmd.CombinedOutput()
}

func compactCraneError(out string, err error) string {
	s := strings.TrimSpace(out)
	if s == "" && err != nil {
		return err.Error()
	}
	lines := strings.Split(s, "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) > 180 {
		return last[:180]
	}
	return last
}

func BuildDownloadFilename(image, platform string) string {
	name := strings.ReplaceAll(image, "/", "_")
	name = strings.ReplaceAll(name, ":", "_")
	name = strings.ReplaceAll(name, "@", "_")
	if platform != "" {
		arch := strings.ReplaceAll(platform, "/", "_")
		name = name + "_" + arch
	}
	return name + ".tar"
}

func FormatBytes(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
