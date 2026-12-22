package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"container-image-downloader/internal/auth"
	"container-image-downloader/internal/registry"
	"container-image-downloader/internal/store"
	"container-image-downloader/web"
)

type ActiveStream struct {
	ID         string             `json:"id"`
	ActorRole  string             `json:"actor_role"`
	ActorID    string             `json:"actor_id"`
	ClientIP   string             `json:"client_ip"`
	Image      string             `json:"image"`
	Platform   string             `json:"platform"`
	StartedAt  time.Time          `json:"started_at"`
	BytesSent  int64              `json:"bytes_sent"`
	TotalBytes int64              `json:"total_bytes"`
	ownerKey   string             `json:"-"`
	cancel     context.CancelFunc `json:"-"`
	bytes      *int64             `json:"-"`
}

type Server struct {
	store     *store.Store
	limiter   *auth.LoginRateLimiter
	loginTmpl *template.Template
	dashTmpl  *template.Template
	streamsMu sync.Mutex
	streams   map[string]*ActiveStream
	staticFS  http.Handler
	startedAt time.Time
}

func New(st *store.Store) (*Server, error) {
	loginBytes, err := web.Assets.ReadFile("templates/login.html")
	if err != nil {
		return nil, err
	}
	dashBytes, err := web.Assets.ReadFile("templates/dashboard.html")
	if err != nil {
		return nil, err
	}
	loginTmpl, err := template.New("login").Parse(string(loginBytes))
	if err != nil {
		return nil, err
	}
	dashTmpl, err := template.New("dashboard").Parse(string(dashBytes))
	if err != nil {
		return nil, err
	}

	s := &Server{
		store:     st,
		limiter:   auth.NewLoginRateLimiter(12, 10*time.Minute),
		loginTmpl: loginTmpl,
		dashTmpl:  dashTmpl,
		streams:   make(map[string]*ActiveStream),
		staticFS:  http.FileServer(http.FS(web.Assets)),
		startedAt: time.Now(),
	}

	s.syncRegistryCredsToDisk()

	// Background session cleanup + WAL checkpoint maintenance
	go func() {
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			st.PurgeExpiredSessions()
			st.CheckpointWAL()
		}
	}()

	return s, nil
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/static/", s.staticFS)
	mux.HandleFunc("/healthz", s.healthzHandler)
	mux.HandleFunc("/login", s.loginHandler)
	mux.HandleFunc("/logout", s.logoutHandler)
	mux.HandleFunc("/", s.requireAuth(s.indexHandler))

	// Common authenticated APIs
	mux.HandleFunc("/api/search", s.requireAuth(s.searchHandler))
	mux.HandleFunc("/api/tags", s.requireAuth(s.tagsHandler))
	mux.HandleFunc("/api/inspect", s.requireAuth(s.inspectHandler))
	mux.HandleFunc("/api/validate", s.requireAuth(s.validateHandler))
	mux.HandleFunc("/api/me", s.requireAuth(s.meHandler))
	mux.HandleFunc("/api/my/streams", s.requireAuth(s.myStreamsHandler))
	mux.HandleFunc("/api/my/streams/kill", s.requireAuth(s.killMyStreamHandler))

	// User account self-service APIs (super_admin / operator / member)
	mux.HandleFunc("/api/my/logs", s.requireUserAccount(s.myLogsHandler))
	mux.HandleFunc("/api/account/password", s.requireUserAccount(s.changePasswordHandler))
	mux.HandleFunc("/api/account/token/rotate", s.requireUserAccount(s.rotateMyTokenHandler))

	// Operator & Super Admin APIs (tokens, share-links, global audit, global stream control)
	mux.HandleFunc("/api/admin/stats", s.requireOperatorOrAdmin(s.adminStatsHandler))
	mux.HandleFunc("/api/admin/tokens", s.requireOperatorOrAdmin(s.tokensHandler))
	mux.HandleFunc("/api/admin/tokens/cleanup", s.requireOperatorOrAdmin(s.cleanupTokensHandler))
	mux.HandleFunc("/api/admin/share-link", s.requireOperatorOrAdmin(s.shareLinkHandler))
	mux.HandleFunc("/api/admin/share-links-batch", s.requireOperatorOrAdmin(s.shareLinksBatchHandler))
	mux.HandleFunc("/api/admin/logs", s.requireOperatorOrAdmin(s.logsHandler))
	mux.HandleFunc("/api/admin/streams", s.requireOperatorOrAdmin(s.activeStreamsHandler))
	mux.HandleFunc("/api/admin/streams/kill", s.requireOperatorOrAdmin(s.killStreamHandler))

	// Super Admin only APIs (user management, upstream registry creds, system guardrails & backups)
	mux.HandleFunc("/api/admin/users", s.requireSuperAdmin(s.usersHandler))
	mux.HandleFunc("/api/admin/users/kick", s.requireSuperAdmin(s.kickUserHandler))
	mux.HandleFunc("/api/admin/config", s.requireSuperAdmin(s.configHandler))
	mux.HandleFunc("/api/admin/registry-creds", s.requireSuperAdmin(s.registryCredsHandler))
	mux.HandleFunc("/api/admin/system-health", s.requireSuperAdmin(s.systemHealthHandler))
	mux.HandleFunc("/api/admin/db-backup", s.requireSuperAdmin(s.dbBackupHandler))
	mux.HandleFunc("/api/admin/cache/clear", s.requireSuperAdmin(s.clearCacheHandler))

	// Streaming download endpoints (verified via Session OR Signed Share URL OR Personal API Token OR Guest Code)
	mux.HandleFunc("/download_stream", s.downloadStreamHandler)
	mux.HandleFunc("/image/", s.downloadStreamHandler)

	return s.withSecurityHeaders(mux)
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) healthzHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"active_streams": s.activeStreamCount(),
		"time":           time.Now().Format(time.RFC3339),
	})
}

func (s *Server) getSession(r *http.Request) (store.Session, bool) {
	c, err := r.Cookie("session_token")
	if err != nil || c.Value == "" {
		return store.Session{}, false
	}
	sess, ok := s.store.GetSession(c.Value)
	if !ok {
		return store.Session{}, false
	}
	sess.Role = store.NormalizeRole(sess.Role)
	if sess.Role == "" {
		s.store.DeleteSession(c.Value)
		return store.Session{}, false
	}

	// If guest token was revoked or expired after login, reject cleanly
	if sess.Role == store.RoleGuest {
		tok, err := s.store.GetToken(sess.Code)
		if err != nil || tok == nil || tok.IsExpired() {
			s.store.DeleteSession(c.Value)
			return store.Session{}, false
		}
		return sess, true
	}

	// User account session: verify user still exists, is enabled, not expired, and sync latest role
	username := sess.Code
	if username == "" {
		username = s.store.GetConfig().AdminUser
	}
	u, err := s.store.GetUserByUsername(username)
	if err != nil || u == nil || !u.Enabled || u.IsExpired() {
		s.store.DeleteSession(c.Value)
		return store.Session{}, false
	}
	sess.Role = u.Role
	sess.Code = u.Username
	return sess, true
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.getSession(r); !ok {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "登录会话已失效，请重新登录"})
				return
			}
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next(w, r)
	}
}

func (s *Server) requireUserAccount(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.getSession(r)
		if !ok || sess.Role == store.RoleGuest {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅登录账号用户有权访问该接口"})
			return
		}
		next(w, r)
	})
}

func (s *Server) requireOperatorOrAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.getSession(r)
		if !ok || !store.CanManageTokens(sess.Role) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "权限不足，仅运维运营员或超级管理员有权访问"})
			return
		}
		next(w, r)
	})
}

func (s *Server) requireSuperAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.getSession(r)
		if !ok || !store.CanManageUsers(sess.Role) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "权限不足，仅超级管理员有权执行该操作"})
			return
		}
		next(w, r)
	})
}

func (s *Server) loginHandler(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.GetConfig()
	if r.Method == http.MethodGet {
		code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("code")))
		if code == "" {
			if _, ok := s.getSession(r); ok {
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		}
		s.renderLogin(w, "", code, code == "", cfg.SiteTitle)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	clientIP := extractClientIP(r)
	if !s.limiter.Allow(clientIP) {
		s.renderLogin(w, "登录尝试过于频繁，请 10 分钟后再试", "", true, cfg.SiteTitle)
		return
	}

	_ = r.ParseForm()
	user := strings.TrimSpace(r.FormValue("username"))
	pass := r.FormValue("password")
	code := strings.ToUpper(strings.TrimSpace(r.FormValue("code")))

	// 1. Multi-user account login (super_admin / operator / member)
	if user != "" || pass != "" {
		u, err := s.store.GetUserByUsername(user)
		if err != nil || u == nil {
			s.limiter.RecordFailure(clientIP)
			s.renderLogin(w, "用户名或密码错误", "", true, cfg.SiteTitle)
			return
		}
		okPass, needsUpgrade := auth.VerifyPassword(pass, u.PasswordHash)
		if !okPass {
			s.limiter.RecordFailure(clientIP)
			s.renderLogin(w, "用户名或密码错误", "", true, cfg.SiteTitle)
			return
		}
		if !u.Enabled {
			s.renderLogin(w, "该账号已被管理员禁用，请联系管理员", "", true, cfg.SiteTitle)
			return
		}
		if u.IsExpired() {
			s.renderLogin(w, "该账号已过有效期，请联系管理员续期", "", true, cfg.SiteTitle)
			return
		}
		if needsUpgrade {
			s.store.UpgradeUserPasswordHash(u.Username, pass)
		}
		s.limiter.Reset(clientIP)
		s.store.TouchUserLastLogin(u.Username)
		sess, err := s.store.CreateSession(u.Role, u.Username, 24*time.Hour)
		if err != nil {
			s.renderLogin(w, "创建登录会话失败，请稍后重试", "", true, cfg.SiteTitle)
			return
		}
		setSessionCookie(w, sess.ID, sess.Expiry)
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	// 2. Guest token login
	if code != "" {
		tok, err := s.store.GetToken(code)
		if err != nil || tok == nil {
			s.limiter.RecordFailure(clientIP)
			s.renderLogin(w, "提货码无效或已被作废", code, false, cfg.SiteTitle)
			return
		}
		if tok.IsExpired() {
			s.renderLogin(w, "该提货码已过期，请联系管理员更换", code, false, cfg.SiteTitle)
			return
		}
		s.limiter.Reset(clientIP)
		sess, err := s.store.CreateSession(store.RoleGuest, tok.Code, 24*time.Hour)
		if err != nil {
			s.renderLogin(w, "创建访客会话失败", code, false, cfg.SiteTitle)
			return
		}
		setSessionCookie(w, sess.ID, sess.Expiry)
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	s.renderLogin(w, "请输入有效账号密码或提货码", "", true, cfg.SiteTitle)
}

func (s *Server) renderLogin(w http.ResponseWriter, errMsg, code string, isAdmin bool, siteTitle string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.loginTmpl.Execute(w, struct {
		Error       string
		Code        string
		IsAdminMode bool
		SiteTitle   string
	}{
		Error:       errMsg,
		Code:        code,
		IsAdminMode: isAdmin,
		SiteTitle:   siteTitle,
	})
}

func (s *Server) logoutHandler(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("session_token"); err == nil && c.Value != "" {
		s.store.DeleteSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "session_token",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login", http.StatusFound)
}

func roleDisplayName(role string) string {
	switch store.NormalizeRole(role) {
	case store.RoleSuperAdmin:
		return "超级管理员"
	case store.RoleOperator:
		return "运维运营员"
	case store.RoleMember:
		return "普通成员"
	case store.RoleGuest:
		return "自助卡密"
	default:
		return role
	}
}

func (s *Server) indexHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.store.IncrementVisits()
	sess, _ := s.getSession(r)
	cfg := s.store.GetConfig()

	remaining := 0
	totalQuota := 0
	quotaUsed := 0
	username := ""
	apiToken := ""
	if sess.Role == store.RoleGuest {
		if tok, err := s.store.GetToken(sess.Code); err == nil && tok != nil {
			totalQuota = tok.Downloads
			quotaUsed = tok.Used
			if tok.Downloads > tok.Used {
				remaining = tok.Downloads - tok.Used
			}
		}
	} else {
		username = sess.Code
		if u, err := s.store.GetUserByUsername(sess.Code); err == nil && u != nil {
			username = u.Username
			totalQuota = u.QuotaLimit
			quotaUsed = u.QuotaUsed
			apiToken = u.APIToken
			if u.QuotaLimit > 0 && u.QuotaLimit > u.QuotaUsed {
				remaining = u.QuotaLimit - u.QuotaUsed
			}
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.dashTmpl.Execute(w, struct {
		Role               string
		RoleLabel          string
		Username           string
		Code               string
		APIToken           string
		Remaining          int
		TotalQuota         int
		QuotaUsed          int
		SiteTitle          string
		IsUserAccount      bool
		CanManageUsers     bool
		CanManageTokens    bool
		CanViewGlobalAudit bool
		CanManageConfig    bool
		CanSignShareLink   bool
	}{
		Role:               sess.Role,
		RoleLabel:          roleDisplayName(sess.Role),
		Username:           username,
		Code:               sess.Code,
		APIToken:           apiToken,
		Remaining:          remaining,
		TotalQuota:         totalQuota,
		QuotaUsed:          quotaUsed,
		SiteTitle:          cfg.SiteTitle,
		IsUserAccount:      sess.Role != store.RoleGuest,
		CanManageUsers:     store.CanManageUsers(sess.Role),
		CanManageTokens:    store.CanManageTokens(sess.Role),
		CanViewGlobalAudit: store.CanViewGlobalAudit(sess.Role),
		CanManageConfig:    store.CanManageConfig(sess.Role),
		CanSignShareLink:   store.CanSignShareLink(sess.Role),
	})
}

func (s *Server) meHandler(w http.ResponseWriter, r *http.Request) {
	sess, _ := s.getSession(r)
	resp := map[string]any{
		"role":       sess.Role,
		"role_label": roleDisplayName(sess.Role),
		"code":       sess.Code,
		"permissions": map[string]bool{
			"manage_users":      store.CanManageUsers(sess.Role),
			"manage_config":     store.CanManageConfig(sess.Role),
			"manage_tokens":     store.CanManageTokens(sess.Role),
			"view_global_audit": store.CanViewGlobalAudit(sess.Role),
			"sign_share_link":   store.CanSignShareLink(sess.Role),
		},
	}
	if sess.Role == store.RoleGuest {
		if tok, err := s.store.GetToken(sess.Code); err == nil && tok != nil {
			rem := tok.Downloads - tok.Used
			if rem < 0 {
				rem = 0
			}
			resp["downloads"] = tok.Downloads
			resp["used"] = tok.Used
			resp["remaining"] = rem
			resp["images"] = tok.Images
			resp["expires_at"] = tok.ExpiresAt
		}
	} else {
		if u, err := s.store.GetUserByUsername(sess.Code); err == nil && u != nil {
			rem := -1 // -1 means unlimited
			if u.Role == store.RoleMember && u.QuotaLimit > 0 {
				rem = u.QuotaLimit - u.QuotaUsed
				if rem < 0 {
					rem = 0
				}
			}
			resp["id"] = u.ID
			resp["username"] = u.Username
			resp["quota_limit"] = u.QuotaLimit
			resp["quota_used"] = u.QuotaUsed
			resp["remaining"] = rem
			resp["expires_at"] = u.ExpiresAt
			resp["api_token"] = u.APIToken
			resp["note"] = u.Note
			resp["last_login_at"] = u.LastLoginAt
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) searchHandler(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	items, err := registry.Search(r.Context(), q)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) tagsHandler(w http.ResponseWriter, r *http.Request) {
	img := strings.TrimSpace(r.URL.Query().Get("image"))
	items, err := registry.ListTags(r.Context(), img)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) inspectHandler(w http.ResponseWriter, r *http.Request) {
	img, plat := extractImageAndPlatform(r)
	info, err := registry.InspectManifest(r.Context(), img, plat)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) validateHandler(w http.ResponseWriter, r *http.Request) {
	sess, _ := s.getSession(r)
	rawImg, rawPlat := extractImageAndPlatform(r)
	cleanImg, err := registry.ValidateImageRef(rawImg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	cleanPlat, err := registry.ValidatePlatform(rawPlat)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	isRetry := false
	remaining := 0
	cacheKey := buildCacheKey(cleanImg, cleanPlat)
	if sess.Role == store.RoleGuest {
		retry, rem, err := s.store.CheckTokenForImage(sess.Code, cacheKey)
		if err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
			return
		}
		isRetry = retry
		remaining = rem
	} else {
		u, retry, err := s.store.CheckUserQuotaForImage(sess.Code, cacheKey)
		if err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
			return
		}
		isRetry = retry
		if u.Role == store.RoleMember && u.QuotaLimit > 0 {
			remaining = u.QuotaLimit - u.QuotaUsed
			if remaining < 0 {
				remaining = 0
			}
		}
	}

	info, err := registry.InspectManifest(r.Context(), cleanImg, cleanPlat)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"is_retry":  isRetry,
		"remaining": remaining,
		"inspect":   info,
	})
}

func (s *Server) shareLinkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	var req struct {
		Image       string `json:"image"`
		Platform    string `json:"platform"`
		ExpireHours int    `json:"expire_hours"` // 0 = permanent
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求参数解析失败"})
		return
	}
	cleanImg, err := registry.ValidateImageRef(req.Image)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	cleanPlat, err := registry.ValidatePlatform(req.Platform)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	var exp int64
	expLabel := "永久有效"
	if req.ExpireHours > 0 {
		t := time.Now().Add(time.Duration(req.ExpireHours) * time.Hour)
		exp = t.Unix()
		expLabel = t.Format("2006-01-02 15:04:05")
	}

	cfg := s.store.GetConfig()
	sig := auth.SignShareLink(cfg.SignSecret, cleanImg, cleanPlat, exp)

	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	origin := fmt.Sprintf("%s://%s", scheme, r.Host)

	q := url.Values{}
	if cleanPlat != "" {
		q.Set("platform", cleanPlat)
	}
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("sig", sig)

	dlURL := fmt.Sprintf("%s/image/%s.tar?%s", origin, cleanImg, q.Encode())
	filename := registry.BuildDownloadFilename(cleanImg, cleanPlat)

	writeJSON(w, http.StatusOK, map[string]string{
		"url":          dlURL,
		"filename":     filename,
		"expires_text": expLabel,
		"curl_cmd":     fmt.Sprintf(`curl -fSL "%s" -o "%s"`, dlURL, filename),
		"wget_cmd":     fmt.Sprintf(`wget -O "%s" "%s"`, filename, dlURL),
		"docker_cmd":   fmt.Sprintf(`curl -fsSL "%s" | docker load`, dlURL),
		"ctr_cmd":      fmt.Sprintf(`curl -fsSL "%s" | ctr -n k8s.io images import -`, dlURL),
	})
}

func (s *Server) shareLinksBatchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	var req struct {
		Images      []string `json:"images"`
		Platform    string   `json:"platform"`
		ExpireHours int      `json:"expire_hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求参数解析失败"})
		return
	}
	if len(req.Images) == 0 || len(req.Images) > 50 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "批量镜像数量需在 1 至 50 之间"})
		return
	}
	cleanPlat, err := registry.ValidatePlatform(req.Platform)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	var exp int64
	expLabel := "永久有效"
	if req.ExpireHours > 0 {
		t := time.Now().Add(time.Duration(req.ExpireHours) * time.Hour)
		exp = t.Unix()
		expLabel = t.Format("2006-01-02 15:04:05")
	}

	cfg := s.store.GetConfig()
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	origin := fmt.Sprintf("%s://%s", scheme, r.Host)

	type batchItem struct {
		Image    string `json:"image"`
		URL      string `json:"url"`
		Filename string `json:"filename"`
	}
	items := make([]batchItem, 0, len(req.Images))
	for _, raw := range req.Images {
		cleanImg, err := registry.ValidateImageRef(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("镜像 %q 无效: %s", raw, err.Error())})
			return
		}
		sig := auth.SignShareLink(cfg.SignSecret, cleanImg, cleanPlat, exp)
		q := url.Values{}
		if cleanPlat != "" {
			q.Set("platform", cleanPlat)
		}
		q.Set("exp", strconv.FormatInt(exp, 10))
		q.Set("sig", sig)
		items = append(items, batchItem{
			Image:    cleanImg,
			URL:      fmt.Sprintf("%s/image/%s.tar?%s", origin, cleanImg, q.Encode()),
			Filename: registry.BuildDownloadFilename(cleanImg, cleanPlat),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"expires_text": expLabel,
		"items":        items,
	})
}

func (s *Server) adminStatsHandler(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetStats()
	cfg := s.store.GetConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"total_visits":       st.TotalVisits,
		"total_users":        st.TotalUsers,
		"active_users":       st.ActiveUsers,
		"total_tokens":       st.TotalTokens,
		"active_tokens":      st.ActiveTokens,
		"total_used":         st.TotalUsed,
		"total_downloads":    st.TotalDownloads,
		"success_downloads":  st.SuccessDownloads,
		"total_bytes":        st.TotalBytes,
		"total_bytes_human":  registry.FormatBytes(st.TotalBytes),
		"active_streams":     s.activeStreamCount(),
		"max_concurrent":     cfg.MaxConcurrent,
		"max_per_user":       cfg.MaxPerUser,
		"pull_timeout_min":   cfg.PullTimeoutMin,
	})
}

func (s *Server) tokensHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := s.store.ListTokens()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, list)

	case http.MethodPost:
		var limit, count, expireHours int
		var note string
		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			var body struct {
				Limit       int    `json:"limit"`
				Count       int    `json:"count"`
				ExpireHours int    `json:"expire_hours"`
				Note        string `json:"note"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			limit, count, expireHours, note = body.Limit, body.Count, body.ExpireHours, body.Note
		} else {
			_ = r.ParseForm()
			limit, _ = strconv.Atoi(r.FormValue("limit"))
			count, _ = strconv.Atoi(r.FormValue("count"))
			expireHours, _ = strconv.Atoi(r.FormValue("expire_hours"))
			note = r.FormValue("note")
		}
		if limit <= 0 {
			limit = 1
		}
		if count <= 0 {
			count = 1
		}
		created, err := s.store.CreateTokensBatch(count, limit, expireHours, note)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		firstCode := ""
		if len(created) > 0 {
			firstCode = created[0].Code
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"code":   firstCode,
			"tokens": created,
			"count":  len(created),
		})

	case http.MethodPut:
		var body struct {
			Code        string `json:"code"`
			Downloads   int    `json:"downloads"`
			Note        string `json:"note"`
			ExpireMode  string `json:"expire_mode"`
			ExpireHours int    `json:"expire_hours"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数解析失败"})
			return
		}
		if err := s.store.UpdateTokenQuota(body.Code, body.Downloads, body.Note, body.ExpireMode, body.ExpireHours); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	case http.MethodDelete:
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		if code == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少卡密编号"})
			return
		}
		if err := s.store.DeleteToken(code); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
	}
}

func (s *Server) cleanupTokensHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	deleted, err := s.store.CleanupInactiveTokens()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "deleted": deleted})
}

func (s *Server) configHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		cfg := s.store.GetConfig()
		writeJSON(w, http.StatusOK, cfg)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}

	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Action         string `json:"action"`
			AdminUser      string `json:"admin_user"`
			AdminPass      string `json:"admin_pass"`
			MaxConcurrent  int    `json:"max_concurrent"`
			MaxPerUser     int    `json:"max_per_user"`
			PullTimeoutMin int    `json:"pull_timeout_min"`
			SiteTitle      string `json:"site_title"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数解析失败"})
			return
		}
		switch body.Action {
		case "rotate_secret":
			if err := s.store.RotateSignSecret(); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "直链签名密钥已轮换，历史直链已全部失效"})
			return
		case "runtime":
			maxPerUser := body.MaxPerUser
			if maxPerUser <= 0 {
				maxPerUser = s.store.GetConfig().MaxPerUser
			}
			if err := s.store.UpdateRuntimeSettings(body.MaxConcurrent, maxPerUser, body.PullTimeoutMin, body.SiteTitle); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "运行护栏参数已保存生效"})
			return
		default:
			if strings.TrimSpace(body.AdminUser) == "" || len(body.AdminPass) < 6 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "用户名不能为空且新密码长度至少 6 位"})
				return
			}
			if err := s.store.UpdateAdminCredentials(body.AdminUser, body.AdminPass); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "relogin": true})
			return
		}
	}

	// Legacy form compatibility
	_ = r.ParseForm()
	newUser := strings.TrimSpace(r.FormValue("admin_user"))
	newPass := r.FormValue("admin_pass")
	if newUser == "" || len(newPass) < 6 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "用户名不能为空且密码长度至少 6 位"})
		return
	}
	if err := s.store.UpdateAdminCredentials(newUser, newPass); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "relogin": true})
}

func (s *Server) logsHandler(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 60
	}
	logs, err := s.store.ListDownloadLogs(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) activeStreamsHandler(w http.ResponseWriter, r *http.Request) {
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	list := make([]ActiveStream, 0, len(s.streams))
	for _, st := range s.streams {
		cp := *st
		cp.BytesSent = atomic.LoadInt64(st.bytes)
		list = append(list, cp)
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) myStreamsHandler(w http.ResponseWriter, r *http.Request) {
	sess, _ := s.getSession(r)
	seeAll := store.CanViewGlobalAudit(sess.Role)
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	list := make([]ActiveStream, 0, len(s.streams))
	for _, st := range s.streams {
		if !seeAll && !strings.EqualFold(st.ActorID, sess.Code) {
			continue
		}
		cp := *st
		cp.BytesSent = atomic.LoadInt64(st.bytes)
		list = append(list, cp)
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) killMyStreamHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	sess, _ := s.getSession(r)
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	s.streamsMu.Lock()
	st, ok := s.streams[id]
	s.streamsMu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "该传输任务已结束或不存在"})
		return
	}
	if !store.CanViewGlobalAudit(sess.Role) && !strings.EqualFold(st.ActorID, sess.Code) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权终止其他用户的传输流"})
		return
	}
	st.cancel()
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

func (s *Server) killStreamHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	s.streamsMu.Lock()
	st, ok := s.streams[id]
	s.streamsMu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "该传输任务已结束或不存在"})
		return
	}
	st.cancel()
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

func (s *Server) downloadStreamHandler(w http.ResponseWriter, r *http.Request) {
	rawImg, rawPlat := extractImageAndPlatform(r)
	cleanImg, err := registry.ValidateImageRef(rawImg)
	if err != nil {
		http.Error(w, "Bad Request: "+err.Error(), http.StatusBadRequest)
		return
	}
	cleanPlat, err := registry.ValidatePlatform(rawPlat)
	if err != nil {
		http.Error(w, "Bad Request: "+err.Error(), http.StatusBadRequest)
		return
	}

	cfg := s.store.GetConfig()
	clientIP := extractClientIP(r)
	cacheKey := buildCacheKey(cleanImg, cleanPlat)

	// Authenticate download request:
	// 1. Signed Share Link (?exp=...&sig=...)
	// 2. Logged-in Session (super_admin / operator / member / guest)
	// 3. Personal User API Token (?token=...) for CLI curl|docker load
	// 4. Direct Guest Code parameter (?code=XXXX) for CLI curl|docker load
	actorRole := ""
	actorID := ""
	guestCodeToConsume := ""
	userToConsume := ""

	expStr := r.URL.Query().Get("exp")
	sigStr := r.URL.Query().Get("sig")
	apiTokParam := strings.TrimSpace(r.URL.Query().Get("token"))
	codeParam := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("code")))

	if sigStr != "" || expStr != "" {
		ok, reason := auth.VerifyShareLink(cfg.SignSecret, cleanImg, cleanPlat, expStr, sigStr)
		if !ok {
			http.Error(w, "Forbidden: "+reason, http.StatusForbidden)
			return
		}
		actorRole = "share_link"
		actorID = "signed-url"
	} else if sess, ok := s.getSession(r); ok {
		actorRole = sess.Role
		actorID = sess.Code
		if sess.Role == store.RoleGuest {
			guestCodeToConsume = sess.Code
		} else {
			userToConsume = sess.Code
		}
	} else if apiTokParam != "" {
		u, err := s.store.GetUserByAPIToken(apiTokParam)
		if err != nil || u == nil {
			http.Error(w, "Unauthorized: 个人直导令牌无效或已重置", http.StatusUnauthorized)
			return
		}
		actorRole = u.Role + "_cli"
		actorID = u.Username
		userToConsume = u.Username
	} else if codeParam != "" {
		actorRole = "guest_cli"
		actorID = codeParam
		guestCodeToConsume = codeParam
	} else {
		http.Error(w, "Unauthorized: 请先登录或使用有效签名直链/个人令牌/提货码", http.StatusUnauthorized)
		return
	}

	// Pre-check guest or user quota before spawning crane
	if guestCodeToConsume != "" {
		if _, _, err := s.store.CheckTokenForImage(guestCodeToConsume, cacheKey); err != nil {
			http.Error(w, "Forbidden: "+err.Error(), http.StatusForbidden)
			return
		}
	}
	if userToConsume != "" {
		if _, _, err := s.store.CheckUserQuotaForImage(userToConsume, cacheKey); err != nil {
			http.Error(w, "Forbidden: "+err.Error(), http.StatusForbidden)
			return
		}
	}

	// Enforce global + per-user concurrency cap with 15s soft queue wait (protects 1.5GB VPS from OOM)
	streamID := auth.GenerateRandomHex(6)
	pullCtx, cancel := context.WithTimeout(r.Context(), time.Duration(cfg.PullTimeoutMin)*time.Minute)
	defer cancel()

	ownerKey := strings.ToLower(actorID)
	if actorRole == "share_link" {
		ownerKey = "ip:" + clientIP
	}
	expectedBytes := registry.GetCachedInspectSize(cleanImg, cleanPlat)

	var bytesCounter int64
	streamObj := &ActiveStream{
		ID:         streamID,
		ActorRole:  actorRole,
		ActorID:    actorID,
		ClientIP:   clientIP,
		Image:      cleanImg,
		Platform:   cleanPlat,
		StartedAt:  time.Now(),
		TotalBytes: expectedBytes,
		ownerKey:   ownerKey,
		cancel:     cancel,
		bytes:      &bytesCounter,
	}

	if err := s.acquireStreamSlot(r.Context(), streamObj, cfg.MaxConcurrent, cfg.MaxPerUser, 15*time.Second); err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		http.Error(w, "Too Many Requests: "+err.Error(), http.StatusTooManyRequests)
		return
	}

	defer func() {
		s.streamsMu.Lock()
		delete(s.streams, streamID)
		s.streamsMu.Unlock()
	}()

	args := []string{"pull"}
	if cleanPlat != "" {
		args = append(args, "--platform", cleanPlat)
	}
	args = append(args, cleanImg, "/dev/stdout")

	// Zero-shell exec bound directly to pullCtx with isolated DOCKER_CONFIG env
	cmd := exec.CommandContext(pullCtx, "crane", args...)
	cmd.Env = registry.CraneEnv()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "Internal Error: 无法建立拉取管道", http.StatusInternalServerError)
		return
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedBuffer{buf: &stderrBuf, max: 4096}

	startTime := time.Now()
	if err := cmd.Start(); err != nil {
		s.store.InsertDownloadLog(store.DownloadLog{
			ActorRole: actorRole, ActorID: actorID, ClientIP: clientIP,
			Image: cleanImg, Platform: cleanPlat, Status: "failed",
			ErrorMsg: "启动 crane 失败: " + err.Error(),
		})
		http.Error(w, "Bad Gateway: crane 启动失败", http.StatusBadGateway)
		return
	}

	// Peek first chunk before committing HTTP 200 tar headers or deducting guest quota.
	// If upstream pull fails immediately (404 / manifest error), user gets clean HTTP error and keeps quota!
	firstBuf := make([]byte, 8192)
	nFirst, readErr := stdout.Read(firstBuf)
	if nFirst == 0 && readErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg == "" && readErr != nil && !errors.Is(readErr, io.EOF) {
			errMsg = readErr.Error()
		}
		if errMsg == "" {
			errMsg = "上游镜像仓库未返回有效数据"
		}
		s.store.InsertDownloadLog(store.DownloadLog{
			ActorRole: actorRole, ActorID: actorID, ClientIP: clientIP,
			Image: cleanImg, Platform: cleanPlat, DurationMs: time.Since(startTime).Milliseconds(),
			Status: "failed", ErrorMsg: truncateStr(errMsg, 300),
		})
		http.Error(w, "镜像拉取失败: "+truncateStr(errMsg, 220), http.StatusBadGateway)
		return
	}

	// Atomically persist guest or user quota consumption to SQLite now that real data is flowing
	deductedGuest := false
	deductedUser := false
	if guestCodeToConsume != "" {
		isRetry, err := s.store.ConsumeTokenForImage(guestCodeToConsume, cacheKey)
		if err != nil {
			cancel()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			http.Error(w, "Forbidden: "+err.Error(), http.StatusForbidden)
			return
		}
		if !isRetry {
			deductedGuest = true
		}
	}
	if userToConsume != "" {
		isRetry, err := s.store.ConsumeUserQuotaForImage(userToConsume, cacheKey)
		if err != nil {
			cancel()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			http.Error(w, "Forbidden: "+err.Error(), http.StatusForbidden)
			return
		}
		if !isRetry {
			deductedUser = true
		}
	}

	filename := registry.BuildDownloadFilename(cleanImg, cleanPlat)
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-store")

	cw := &countingWriter{w: w, counter: &bytesCounter}
	_, writeErr := cw.Write(firstBuf[:nFirst])
	if writeErr == nil && readErr == nil {
		_, writeErr = io.Copy(cw, stdout)
	}

	if writeErr != nil {
		// Client aborted download mid-stream: kill crane immediately so zero orphan processes remain
		cancel()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}

	waitErr := cmd.Wait()
	durMs := time.Since(startTime).Milliseconds()
	totalBytes := atomic.LoadInt64(&bytesCounter)

	status := "success"
	errMsg := ""
	if writeErr != nil {
		status = "aborted"
		errMsg = "客户端中断或连接关闭"
	} else if pullCtx.Err() != nil {
		status = "aborted"
		if errors.Is(pullCtx.Err(), context.DeadlineExceeded) {
			errMsg = "拉取超时自动终止"
		} else {
			errMsg = "任务被管理员或客户端中止"
		}
	} else if waitErr != nil {
		status = "failed"
		errMsg = truncateStr(strings.TrimSpace(stderrBuf.String()), 300)
		if errMsg == "" {
			errMsg = waitErr.Error()
		}
		// Auto-refund newly deducted quota when upstream pull fails mid-stream
		if deductedGuest {
			s.store.RefundTokenForImage(guestCodeToConsume, cacheKey)
			errMsg += " (已自动退回本次配额)"
		}
		if deductedUser {
			s.store.RefundUserQuotaForImage(userToConsume, cacheKey)
			errMsg += " (已自动退回本次配额)"
		}
	}

	s.store.InsertDownloadLog(store.DownloadLog{
		ActorRole:  actorRole,
		ActorID:    actorID,
		ClientIP:   clientIP,
		Image:      cleanImg,
		Platform:   cleanPlat,
		BytesSent:  totalBytes,
		DurationMs: durMs,
		Status:     status,
		ErrorMsg:   errMsg,
	})
	log.Printf("[stream] id=%s role=%s actor=%s ip=%s img=%s plat=%s bytes=%d dur=%dms status=%s",
		streamID, actorRole, actorID, clientIP, cleanImg, cleanPlat, totalBytes, durMs, status)
}

func (s *Server) acquireStreamSlot(ctx context.Context, obj *ActiveStream, maxGlobal, maxPerUser int, maxWait time.Duration) error {
	if maxGlobal < 1 {
		maxGlobal = 1
	}
	if maxPerUser < 1 {
		maxPerUser = 1
	}
	deadline := time.Now().Add(maxWait)
	for {
		s.streamsMu.Lock()
		globalCount := len(s.streams)
		userCount := 0
		for _, st := range s.streams {
			if st.ownerKey == obj.ownerKey {
				userCount++
			}
		}
		if globalCount < maxGlobal && userCount < maxPerUser {
			s.streams[obj.ID] = obj
			s.streamsMu.Unlock()
			return nil
		}
		s.streamsMu.Unlock()

		if time.Now().After(deadline) {
			if userCount >= maxPerUser {
				return fmt.Errorf("当前账号并发拉取流已达单人上限 (%d)，等待超时请稍后重试", maxPerUser)
			}
			return fmt.Errorf("当前全局并发拉取流已达上限 (%d)，排队超时请稍后重试", maxGlobal)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *Server) activeStreamCount() int {
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	return len(s.streams)
}

func extractImageAndPlatform(r *http.Request) (string, string) {
	image := strings.TrimSpace(r.URL.Query().Get("image"))
	if image == "" && strings.HasPrefix(r.URL.Path, "/image/") {
		image = strings.TrimPrefix(r.URL.Path, "/image/")
		if strings.HasSuffix(image, ".tar.gz") {
			image = strings.TrimSuffix(image, ".tar.gz")
		} else if strings.HasSuffix(image, ".tar") {
			image = strings.TrimSuffix(image, ".tar")
		}
	}
	platform := strings.TrimSpace(r.URL.Query().Get("platform"))
	return image, platform
}

func buildCacheKey(image, platform string) string {
	norm := registry.NormalizeImageRef(image)
	if platform != "" {
		return norm + "|" + platform
	}
	return norm
}

func extractClientIP(r *http.Request) string {
	remoteHost := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		remoteHost = host
	}
	if isTrustedProxy(remoteHost) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[0]); ip != "" && net.ParseIP(ip) != nil {
				return ip
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" && net.ParseIP(xri) != nil {
			return xri
		}
	}
	return remoteHost
}

func isTrustedProxy(remoteHost string) bool {
	if ip := net.ParseIP(remoteHost); ip != nil && ip.IsLoopback() {
		return true
	}
	v := strings.ToLower(strings.TrimSpace(os.Getenv("TRUST_PROXY")))
	return v == "1" || v == "true" || v == "yes"
}

func setSessionCookie(w http.ResponseWriter, val string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     "session_token",
		Value:    val,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type countingWriter struct {
	w       http.ResponseWriter
	counter *int64
}

func (cw *countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	if n > 0 {
		atomic.AddInt64(cw.counter, int64(n))
	}
	if fl, ok := cw.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (lb *limitedBuffer) Write(p []byte) (int, error) {
	remain := lb.max - lb.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			lb.buf.Write(p[:remain])
		} else {
			lb.buf.Write(p)
		}
	}
	return len(p), nil
}

func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
