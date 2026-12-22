package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"container-image-downloader/internal/registry"
)

func (s *Server) syncRegistryCredsToDisk() {
	creds, err := s.store.ListRegistryCreds()
	if err != nil {
		log.Printf("[registry-creds] list error: %v", err)
		return
	}
	entries := make([]registry.DockerAuthEntry, 0, len(creds))
	for _, c := range creds {
		entries = append(entries, registry.DockerAuthEntry{
			Host:     c.RegistryHost,
			Username: c.Username,
			Secret:   c.Secret,
		})
	}
	baseDir := filepath.Dir(s.store.Path())
	if baseDir == "" || baseDir == "." {
		if wd, err := os.Getwd(); err == nil {
			baseDir = wd
		}
	}
	cfgDir := filepath.Join(baseDir, ".docker-auth")
	if err := registry.SyncDockerConfig(cfgDir, entries); err != nil {
		log.Printf("[registry-creds] sync docker config error: %v", err)
	}
}

func (s *Server) registryCredsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := s.store.ListRegistryCreds()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, list)

	case http.MethodPost:
		var body struct {
			RegistryHost string `json:"registry_host"`
			Username     string `json:"username"`
			Secret       string `json:"secret"`
			Note         string `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求参数解析失败"})
			return
		}
		rec, err := s.store.UpsertRegistryCred(body.RegistryHost, body.Username, body.Secret, body.Note)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.syncRegistryCredsToDisk()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "cred": rec})

	case http.MethodDelete:
		id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("id")), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的凭据 ID"})
			return
		}
		if err := s.store.DeleteRegistryCred(id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		s.syncRegistryCredsToDisk()
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
	}
}

func (s *Server) clearCacheHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	registry.ClearAllCaches()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "内存清单与标签缓存已清空"})
}

func (s *Server) systemHealthHandler(w http.ResponseWriter, r *http.Request) {
	forceRL := r.URL.Query().Get("refresh") == "1"

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	rssBytes := readProcessRSSBytes()
	if rssBytes == 0 {
		rssBytes = int64(ms.Sys)
	}

	dbPath := s.store.Path()
	dbSize := fileSizeOrZero(dbPath)
	walSize := fileSizeOrZero(dbPath + "-wal")
	dbDir := filepath.Dir(dbPath)
	if dbDir == "" {
		dbDir = "."
	}
	ds, _ := getDiskStats(dbDir)

	hu, hs, _ := s.store.GetDockerHubCred()
	rl := registry.GetDockerHubRateLimit(r.Context(), hu, hs, forceRL)
	cm := registry.GetCacheMetrics()

	uptimeSec := int64(time.Since(s.startedAt).Seconds())
	writeJSON(w, http.StatusOK, map[string]any{
		"uptime_sec":       uptimeSec,
		"goroutines":       runtime.NumGoroutine(),
		"mem_rss_bytes":    rssBytes,
		"mem_rss_human":    registry.FormatBytes(rssBytes),
		"mem_heap_human":   registry.FormatBytes(int64(ms.HeapAlloc)),
		"db_size_bytes":    dbSize,
		"db_size_human":    registry.FormatBytes(dbSize),
		"wal_size_human":   registry.FormatBytes(walSize),
		"disk_total_human": registry.FormatBytes(int64(ds.TotalBytes)),
		"disk_free_human":  registry.FormatBytes(int64(ds.FreeBytes)),
		"disk_used_pct":    math.Round(ds.UsedPct*10) / 10,
		"disk_low_warn":    ds.TotalBytes > 0 && ds.FreeBytes < 500*1024*1024,
		"cache":            cm,
		"docker_hub_limit": rl,
		"active_streams":   s.activeStreamCount(),
	})
}

func (s *Server) dbBackupHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	tmpDir := os.TempDir()
	ts := time.Now().Format("20060102_150405")
	tmpFile := filepath.Join(tmpDir, fmt.Sprintf("cid_backup_%s_%d.db", ts, time.Now().UnixNano()))
	defer os.Remove(tmpFile)

	if err := s.store.BackupTo(tmpFile); err != nil {
		http.Error(w, "数据库快照导出失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	f, err := os.Open(tmpFile)
	if err != nil {
		http.Error(w, "读取快照文件失败", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	st, _ := f.Stat()
	filename := fmt.Sprintf("fetcher_backup_%s.db", ts)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	if st != nil {
		w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	}
	_, _ = io.Copy(w, f)
}

func fileSizeOrZero(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return 0
}

func readProcessRSSBytes() int64 {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}
