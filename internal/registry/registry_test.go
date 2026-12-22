package registry

import (
	"testing"
	"time"
)

func TestValidateImageRefBlocksInjection(t *testing.T) {
	valid := []string{
		"nginx",
		"nginx:1.27-alpine",
		"library/mysql:8.0",
		"registry.k8s.io/ingress-nginx/controller:v1.11.2",
		"ghcr.io/open-webui/open-webui:main",
		"quay.io/prometheus/node-exporter:v1.8.2",
		"localhost:5000/app:v1",
		"registry.example.com:8443/team/service:1.2.3",
		"10.20.30.163:8080/devops/api@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"gcr.io/distroless/static-debian12@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	for _, ref := range valid {
		if _, err := ValidateImageRef(ref); err != nil {
			t.Fatalf("expected valid ref %q, got err: %v", ref, err)
		}
	}

	malicious := []string{
		"",
		"nginx' ; id #",
		"nginx'$(id)'",
		"nginx\nid",
		"--platform=linux/amd64",
		"nginx;rm -rf /",
		"nginx|cat /etc/passwd",
		"nginx`whoami`",
		"../etc/passwd",
		"nginx with space",
	}
	for _, ref := range malicious {
		if _, err := ValidateImageRef(ref); err == nil {
			t.Fatalf("expected malicious ref %q to be rejected", ref)
		}
	}
}

func TestValidatePlatform(t *testing.T) {
	for _, p := range []string{"", "linux/amd64", "linux/arm64", "linux/arm/v7"} {
		if _, err := ValidatePlatform(p); err != nil {
			t.Fatalf("expected valid platform %q, got %v", p, err)
		}
	}
	for _, p := range []string{"-x", "linux/amd64' ; id", "linux/amd64;ls", "invalid"} {
		if _, err := ValidatePlatform(p); err == nil {
			t.Fatalf("expected invalid platform %q to fail", p)
		}
	}
}

func TestNormalizeImageRef(t *testing.T) {
	cases := map[string]string{
		"nginx":                           "nginx:latest",
		"library/nginx":                   "library/nginx:latest",
		"nginx:1.27-alpine":               "nginx:1.27-alpine",
		"registry.k8s.io/pause":           "registry.k8s.io/pause:latest",
		"registry.k8s.io/pause:3.9":       "registry.k8s.io/pause:3.9",
		"localhost:5000/app":              "localhost:5000/app:latest",
		"localhost:5000/app:v2":           "localhost:5000/app:v2",
		"alpine@sha256:0123456789abcdef":  "alpine@sha256:0123456789abcdef",
	}
	for in, want := range cases {
		if got := NormalizeImageRef(in); got != want {
			t.Fatalf("NormalizeImageRef(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSortTagsSemverPriority(t *testing.T) {
	tags := []string{"stable-perl", "1.25.0", "1.27.5-alpine", "1.27.5", "latest", "1.27.5-slim", "1.9.0", "stable"}
	SortTags(tags)
	wantPrefix := []string{"latest", "1.27.5", "1.27.5-alpine", "1.27.5-slim", "1.25.0", "1.9.0", "stable"}
	for i, w := range wantPrefix {
		if tags[i] != w {
			t.Fatalf("SortTags[%d] = %q, want %q (full=%v)", i, tags[i], w, tags)
		}
	}
}

func TestTTLCacheAndDockerConfigSync(t *testing.T) {
	ClearAllCaches()
	inspectCache.Set("nginx:latest|linux/amd64", &InspectResult{Image: "nginx:latest", Platform: "linux/amd64", SizeBytes: 123456}, 5*time.Minute)
	if sz := GetCachedInspectSize("nginx", "linux/amd64"); sz != 123456 {
		t.Fatalf("expected cached size 123456 for normalized nginx, got %d", sz)
	}
	cfgDir := t.TempDir()
	err := SyncDockerConfig(cfgDir, []DockerAuthEntry{{Host: "index.docker.io", Username: "u1", Secret: "p1"}})
	if err != nil {
		t.Fatalf("SyncDockerConfig failed: %v", err)
	}
	// SyncDockerConfig must clear caches so authenticated pulls take effect immediately
	if sz := GetCachedInspectSize("nginx", "linux/amd64"); sz != 0 {
		t.Fatalf("expected cache cleared after SyncDockerConfig, got %d", sz)
	}
	if lim, win := parseRateLimitHeader("100;w=3600"); lim != 100 || win != 3600 {
		t.Fatalf("parseRateLimitHeader failed: %d %d", lim, win)
	}
}
