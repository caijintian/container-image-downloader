package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"container-image-downloader/internal/auth"

	_ "modernc.org/sqlite"
)

const (
	RoleSuperAdmin = "super_admin"
	RoleOperator   = "operator"
	RoleMember     = "member"
	RoleGuest      = "guest"
)

func NormalizeRole(r string) string {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "admin", RoleSuperAdmin:
		return RoleSuperAdmin
	case RoleOperator:
		return RoleOperator
	case RoleMember:
		return RoleMember
	case RoleGuest:
		return RoleGuest
	default:
		return ""
	}
}

func IsValidUserRole(r string) bool {
	nr := NormalizeRole(r)
	return nr == RoleSuperAdmin || nr == RoleOperator || nr == RoleMember
}

func CanManageUsers(role string) bool     { return NormalizeRole(role) == RoleSuperAdmin }
func CanManageConfig(role string) bool    { return NormalizeRole(role) == RoleSuperAdmin }
func CanManageTokens(role string) bool    { r := NormalizeRole(role); return r == RoleSuperAdmin || r == RoleOperator }
func CanViewGlobalAudit(role string) bool { r := NormalizeRole(role); return r == RoleSuperAdmin || r == RoleOperator }
func CanSignShareLink(role string) bool   { r := NormalizeRole(role); return r == RoleSuperAdmin || r == RoleOperator }

var (
	ErrTokenNotFound      = errors.New("提货码不存在或已被作废")
	ErrTokenExpired       = errors.New("提货码已过期")
	ErrTokenExhausted     = errors.New("下载次数已用尽")
	ErrUserNotFound       = errors.New("用户不存在")
	ErrUserExists         = errors.New("用户名已存在")
	ErrUserDisabled       = errors.New("该账号已被管理员禁用")
	ErrUserExpired        = errors.New("该账号已过有效期，请联系管理员续期")
	ErrUserQuotaExhausted = errors.New("当前账号下载配额已用尽，请联系管理员扩容")
	ErrLastSuperAdmin     = errors.New("系统至少需保留 1 个启用状态的超级管理员账号")
	ErrInvalidPassword    = errors.New("原密码验证失败")
)

type User struct {
	ID             int64      `json:"id"`
	Username       string     `json:"username"`
	PasswordHash   string     `json:"-"`
	Role           string     `json:"role"`
	Enabled        bool       `json:"enabled"`
	QuotaLimit     int        `json:"quota_limit"` // 0 = unlimited
	QuotaUsed      int        `json:"quota_used"`
	UnlockedImages []string   `json:"unlocked_images"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	APIToken       string     `json:"-"`
	Note           string     `json:"note"`
	CreatedAt      time.Time  `json:"created_at"`
	LastLoginAt    *time.Time `json:"last_login_at,omitempty"`
}

func (u *User) IsExpired() bool {
	return u.ExpiresAt != nil && !u.ExpiresAt.IsZero() && time.Now().After(*u.ExpiresAt)
}

type AppConfig struct {
	AdminUser      string `json:"admin_user"`
	AdminPass      string `json:"-"`
	SignSecret     string `json:"-"`
	MaxConcurrent  int    `json:"max_concurrent"`
	MaxPerUser     int    `json:"max_per_user"`
	PullTimeoutMin int    `json:"pull_timeout_min"`
	SiteTitle      string `json:"site_title"`
}

type GuestToken struct {
	Code      string     `json:"code"`
	Downloads int        `json:"downloads"`
	Used      int        `json:"used"`
	Images    []string   `json:"images"`
	Note      string     `json:"note"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

func (t *GuestToken) IsExpired() bool {
	return t.ExpiresAt != nil && !t.ExpiresAt.IsZero() && time.Now().After(*t.ExpiresAt)
}

type Session struct {
	ID     string
	Role   string // "admin" or "guest"
	Code   string
	Expiry time.Time
}

type DownloadLog struct {
	ID         int64     `json:"id"`
	ActorRole  string    `json:"actor_role"`
	ActorID    string    `json:"actor_id"`
	ClientIP   string    `json:"client_ip"`
	Image      string    `json:"image"`
	Platform   string    `json:"platform"`
	BytesSent  int64     `json:"bytes_sent"`
	DurationMs int64     `json:"duration_ms"`
	Status     string    `json:"status"`
	ErrorMsg   string    `json:"error_msg"`
	CreatedAt  time.Time `json:"created_at"`
}

type Stats struct {
	TotalVisits      int64 `json:"total_visits"`
	TotalUsers       int64 `json:"total_users"`
	ActiveUsers      int64 `json:"active_users"`
	TotalTokens      int64 `json:"total_tokens"`
	ActiveTokens     int64 `json:"active_tokens"`
	TotalUsed        int64 `json:"total_used"`
	TotalDownloads   int64 `json:"total_downloads"`
	SuccessDownloads int64 `json:"success_downloads"`
	TotalBytes       int64 `json:"total_bytes"`
}

type Store struct {
	db     *sql.DB
	dbPath string
	mu     sync.Mutex
}

func Open(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	// Single writer pool eliminates SQLITE_BUSY under concurrent Go handlers
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA busy_timeout=5000;`,
		`PRAGMA synchronous=NORMAL;`,
	}
	for _, p := range pragmas {
		_, _ = db.Exec(p)
	}

	s := &Store{db: db, dbPath: dbPath}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Path() string {
	return s.dbPath
}

func (s *Store) CheckpointWAL() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`)
}

// BackupTo creates a consistent standalone SQLite snapshot using VACUUM INTO.
func (s *Store) BackupTo(destPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`)
	_, err := s.db.Exec(`VACUUM INTO ?`, destPath)
	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS config (
			key TEXT PRIMARY KEY,
			value TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS tokens (
			code TEXT PRIMARY KEY,
			downloads INTEGER NOT NULL DEFAULT 1,
			used INTEGER NOT NULL DEFAULT 0,
			images TEXT NOT NULL DEFAULT '[]',
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			role TEXT NOT NULL,
			code TEXT NOT NULL DEFAULT '',
			expiry DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT NOT NULL UNIQUE COLLATE NOCASE,
			password_hash TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'member',
			enabled INTEGER NOT NULL DEFAULT 1,
			quota_limit INTEGER NOT NULL DEFAULT 0,
			quota_used INTEGER NOT NULL DEFAULT 0,
			expires_at TEXT NOT NULL DEFAULT '',
			api_token TEXT NOT NULL UNIQUE,
			note TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL,
			last_login_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS registry_creds (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			registry_host TEXT NOT NULL UNIQUE COLLATE NOCASE,
			username TEXT NOT NULL,
			secret TEXT NOT NULL,
			note TEXT NOT NULL DEFAULT '',
			updated_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS download_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			actor_role TEXT NOT NULL,
			actor_id TEXT NOT NULL,
			client_ip TEXT NOT NULL,
			image TEXT NOT NULL,
			platform TEXT NOT NULL DEFAULT '',
			bytes_sent INTEGER NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			error_msg TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL
		)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate create table: %w", err)
		}
	}

	// Idempotent column upgrades for existing production fetcher.db
	s.ensureColumn("tokens", "note", "TEXT NOT NULL DEFAULT ''")
	s.ensureColumn("tokens", "expires_at", "TEXT NOT NULL DEFAULT ''")
	s.ensureColumn("users", "unlocked_images", "TEXT NOT NULL DEFAULT '[]'")

	// Ensure baseline config keys exist without overwriting existing admin credentials
	if v, err := s.getConfigRaw("admin_user"); err != nil || v == "" {
		_ = s.setConfigRaw("admin_user", "admin")
		_ = s.setConfigRaw("admin_pass", auth.HashPassword("admin123456"))
	}
	if v, err := s.getConfigRaw("sign_secret"); err != nil || v == "" {
		_ = s.setConfigRaw("sign_secret", auth.GenerateRandomHex(32))
	}
	if v, err := s.getConfigRaw("total_visits"); err != nil || v == "" {
		_ = s.setConfigRaw("total_visits", "0")
	}
	if v, err := s.getConfigRaw("max_concurrent"); err != nil || v == "" {
		_ = s.setConfigRaw("max_concurrent", "3")
	}
	if v, err := s.getConfigRaw("max_per_user"); err != nil || v == "" {
		_ = s.setConfigRaw("max_per_user", "2")
	}
	if v, err := s.getConfigRaw("pull_timeout_min"); err != nil || v == "" {
		_ = s.setConfigRaw("pull_timeout_min", "30")
	}
	if v, err := s.getConfigRaw("site_title"); err != nil || v == "" {
		_ = s.setConfigRaw("site_title", "容器镜像下载系统")
	}
	// Seamless one-time migration of existing admin_user/admin_pass from config into users table as super_admin
	var userCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&userCount); err == nil && userCount == 0 {
		adminUser, _ := s.getConfigRaw("admin_user")
		adminPass, _ := s.getConfigRaw("admin_pass")
		if strings.TrimSpace(adminUser) == "" {
			adminUser = "admin"
		}
		if adminPass == "" {
			adminPass = auth.HashPassword("admin123456")
		}
		nowISO := time.Now().UTC().Format(time.RFC3339)
		_, _ = s.db.Exec(
			`INSERT INTO users (username, password_hash, role, enabled, quota_limit, quota_used, expires_at, api_token, note, created_at, last_login_at)
			 VALUES (?, ?, ?, 1, 0, 0, '', ?, '系统初始超级管理员', ?, '')`,
			strings.TrimSpace(adminUser), adminPass, RoleSuperAdmin, auth.GenerateRandomHex(16), nowISO,
		)
		// Seamlessly upgrade any existing active legacy admin sessions
		_, _ = s.db.Exec(`UPDATE sessions SET role = ?, code = ? WHERE role = 'admin'`, RoleSuperAdmin, strings.TrimSpace(adminUser))
	}
	// Seed cumulative download counters once from existing download_logs so ring-buffer pruning never loses totals
	if v, err := s.getConfigRaw("cum_downloads"); err != nil || v == "" {
		var dlCount, okCount, bytesSum sql.NullInt64
		_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN status='success' THEN 1 ELSE 0 END), 0), COALESCE(SUM(bytes_sent), 0) FROM download_logs`).
			Scan(&dlCount, &okCount, &bytesSum)
		_ = s.setConfigRaw("cum_downloads", strconv.FormatInt(dlCount.Int64, 10))
		_ = s.setConfigRaw("cum_success_downloads", strconv.FormatInt(okCount.Int64, 10))
		_ = s.setConfigRaw("cum_bytes_sent", strconv.FormatInt(bytesSum.Int64, 10))
	}
	return nil
}

func (s *Store) ensureColumn(table, col, colDef string) {
	rows, err := s.db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			if strings.EqualFold(name, col) {
				return
			}
		}
	}
	_, _ = s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, col, colDef))
}

func (s *Store) getConfigRaw(key string) (string, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM config WHERE key = ?`, key).Scan(&val)
	return val, err
}

func (s *Store) setConfigRaw(key, val string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO config (key, value) VALUES (?, ?)`, key, val)
	return err
}

func (s *Store) GetConfig() AppConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := AppConfig{
		AdminUser:      "admin",
		MaxConcurrent:  3,
		MaxPerUser:     2,
		PullTimeoutMin: 30,
		SiteTitle:      "容器镜像下载系统",
	}
	if v, err := s.getConfigRaw("admin_user"); err == nil && v != "" {
		cfg.AdminUser = v
	}
	if v, err := s.getConfigRaw("admin_pass"); err == nil {
		cfg.AdminPass = v
	}
	if v, err := s.getConfigRaw("sign_secret"); err == nil {
		cfg.SignSecret = v
	}
	if v, err := s.getConfigRaw("max_concurrent"); err == nil {
		if n, e := strconv.Atoi(v); e == nil && n >= 1 && n <= 20 {
			cfg.MaxConcurrent = n
		}
	}
	if v, err := s.getConfigRaw("max_per_user"); err == nil {
		if n, e := strconv.Atoi(v); e == nil && n >= 1 && n <= 10 {
			cfg.MaxPerUser = n
		}
	}
	if v, err := s.getConfigRaw("pull_timeout_min"); err == nil {
		if n, e := strconv.Atoi(v); e == nil && n >= 1 && n <= 180 {
			cfg.PullTimeoutMin = n
		}
	}
	if v, err := s.getConfigRaw("site_title"); err == nil && v != "" {
		cfg.SiteTitle = v
	}
	return cfg
}

func (s *Store) UpdateAdminCredentials(newUser, newPlainPass string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.setConfigRaw("admin_user", strings.TrimSpace(newUser)); err != nil {
		return err
	}
	if newPlainPass != "" {
		if err := s.setConfigRaw("admin_pass", auth.HashPassword(newPlainPass)); err != nil {
			return err
		}
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE role = 'admin'`)
	return nil
}

func (s *Store) UpgradeAdminPasswordHash(plain string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.setConfigRaw("admin_pass", auth.HashPassword(plain))
}

func (s *Store) UpdateRuntimeSettings(maxConcurrent, maxPerUser, pullTimeoutMin int, siteTitle string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	if maxConcurrent > 20 {
		maxConcurrent = 20
	}
	if maxPerUser < 1 {
		maxPerUser = 1
	}
	if maxPerUser > maxConcurrent {
		maxPerUser = maxConcurrent
	}
	if maxPerUser > 10 {
		maxPerUser = 10
	}
	if pullTimeoutMin < 1 {
		pullTimeoutMin = 1
	}
	if pullTimeoutMin > 180 {
		pullTimeoutMin = 180
	}
	if err := s.setConfigRaw("max_concurrent", strconv.Itoa(maxConcurrent)); err != nil {
		return err
	}
	if err := s.setConfigRaw("max_per_user", strconv.Itoa(maxPerUser)); err != nil {
		return err
	}
	if err := s.setConfigRaw("pull_timeout_min", strconv.Itoa(pullTimeoutMin)); err != nil {
		return err
	}
	if strings.TrimSpace(siteTitle) != "" {
		_ = s.setConfigRaw("site_title", strings.TrimSpace(siteTitle))
	}
	return nil
}

func (s *Store) RotateSignSecret() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setConfigRaw("sign_secret", auth.GenerateRandomHex(32))
}

func (s *Store) IncrementVisits() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var curr int64
	if v, err := s.getConfigRaw("total_visits"); err == nil {
		curr, _ = strconv.ParseInt(v, 10, 64)
	}
	_ = s.setConfigRaw("total_visits", strconv.FormatInt(curr+1, 10))
}

// --- Sessions ---

func (s *Store) CreateSession(role, code string, ttl time.Duration) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := Session{
		ID:     auth.GenerateSessionID(),
		Role:   role,
		Code:   code,
		Expiry: time.Now().Add(ttl),
	}
	_, err := s.db.Exec(
		`INSERT INTO sessions (id, role, code, expiry) VALUES (?, ?, ?, ?)`,
		sess.ID, sess.Role, sess.Code, sess.Expiry.UTC().Format(time.RFC3339),
	)
	return sess, err
}

func (s *Store) GetSession(id string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sess Session
	var expStr string
	err := s.db.QueryRow(`SELECT id, role, code, expiry FROM sessions WHERE id = ?`, id).
		Scan(&sess.ID, &sess.Role, &sess.Code, &expStr)
	if err != nil {
		return Session{}, false
	}
	exp, err := parseFlexibleTime(expStr)
	if err != nil || time.Now().After(exp) {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
		return Session{}, false
	}
	sess.Expiry = exp
	return sess, true
}

func (s *Store) DeleteSession(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
}

func (s *Store) PurgeExpiredSessions() {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, expiry FROM sessions`)
	if err != nil {
		return
	}
	var expired []string
	now := time.Now()
	for rows.Next() {
		var id, expStr string
		if rows.Scan(&id, &expStr) == nil {
			if t, err := parseFlexibleTime(expStr); err != nil || now.After(t) {
				expired = append(expired, id)
			}
		}
	}
	_ = rows.Close()
	for _, id := range expired {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	}
}

// --- Tokens ---

func (s *Store) ListTokens() ([]GuestToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT code, downloads, used, images, note, expires_at, created_at FROM tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]GuestToken, 0)
	for rows.Next() {
		t, err := scanTokenRow(rows)
		if err == nil {
			list = append(list, *t)
		}
	}
	return list, nil
}

func (s *Store) GetToken(code string) (*GuestToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getTokenLocked(code)
}

func (s *Store) getTokenLocked(code string) (*GuestToken, error) {
	row := s.db.QueryRow(
		`SELECT code, downloads, used, images, note, expires_at, created_at FROM tokens WHERE code = ?`,
		strings.ToUpper(strings.TrimSpace(code)),
	)
	var t GuestToken
	var imagesStr, noteStr, expStr, createdStr string
	if err := row.Scan(&t.Code, &t.Downloads, &t.Used, &imagesStr, &noteStr, &expStr, &createdStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTokenNotFound
		}
		return nil, err
	}
	if imagesStr != "" {
		_ = json.Unmarshal([]byte(imagesStr), &t.Images)
	}
	if t.Images == nil {
		t.Images = []string{}
	}
	t.Note = noteStr
	if expStr != "" {
		if exp, err := parseFlexibleTime(expStr); err == nil {
			t.ExpiresAt = &exp
		}
	}
	if cr, err := parseFlexibleTime(createdStr); err == nil {
		t.CreatedAt = cr
	}
	return &t, nil
}

func (s *Store) CreateTokensBatch(count, limit int, expireHours int, note string) ([]GuestToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if count < 1 {
		count = 1
	}
	if count > 50 {
		count = 50
	}
	if limit < 1 {
		limit = 1
	}

	var expPtr *time.Time
	expStr := ""
	if expireHours > 0 {
		t := time.Now().Add(time.Duration(expireHours) * time.Hour)
		expPtr = &t
		expStr = t.UTC().Format(time.RFC3339)
	}

	created := make([]GuestToken, 0, count)
	now := time.Now()
	for i := 0; i < count; i++ {
		code := auth.GenerateTokenCode()
		// Guard against rare collision
		for {
			if _, err := s.getTokenLocked(code); errors.Is(err, ErrTokenNotFound) {
				break
			}
			code = auth.GenerateTokenCode()
		}
		tok := GuestToken{
			Code:      code,
			Downloads: limit,
			Used:      0,
			Images:    []string{},
			Note:      strings.TrimSpace(note),
			ExpiresAt: expPtr,
			CreatedAt: now,
		}
		_, err := s.db.Exec(
			`INSERT INTO tokens (code, downloads, used, images, note, expires_at, created_at) VALUES (?, ?, 0, '[]', ?, ?, ?)`,
			tok.Code, tok.Downloads, tok.Note, expStr, now.UTC().Format(time.RFC3339),
		)
		if err != nil {
			return created, err
		}
		created = append(created, tok)
	}
	return created, nil
}

func (s *Store) UpdateTokenQuota(code string, downloads int, note string, expireMode string, expireHours int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if downloads < 1 {
		downloads = 1
	}
	cleanCode := strings.ToUpper(strings.TrimSpace(code))
	tok, err := s.getTokenLocked(cleanCode)
	if err != nil {
		return err
	}

	var res sql.Result
	switch strings.ToLower(strings.TrimSpace(expireMode)) {
	case "never":
		res, err = s.db.Exec(
			`UPDATE tokens SET downloads = ?, note = ?, expires_at = '' WHERE code = ?`,
			downloads, strings.TrimSpace(note), cleanCode,
		)
	case "extend":
		if expireHours < 1 {
			expireHours = 24
		}
		base := time.Now()
		if tok.ExpiresAt != nil && tok.ExpiresAt.After(base) {
			base = *tok.ExpiresAt
		}
		newExp := base.Add(time.Duration(expireHours) * time.Hour).UTC().Format(time.RFC3339)
		res, err = s.db.Exec(
			`UPDATE tokens SET downloads = ?, note = ?, expires_at = ? WHERE code = ?`,
			downloads, strings.TrimSpace(note), newExp, cleanCode,
		)
	case "set":
		if expireHours < 1 {
			expireHours = 24
		}
		newExp := time.Now().Add(time.Duration(expireHours) * time.Hour).UTC().Format(time.RFC3339)
		res, err = s.db.Exec(
			`UPDATE tokens SET downloads = ?, note = ?, expires_at = ? WHERE code = ?`,
			downloads, strings.TrimSpace(note), newExp, cleanCode,
		)
	default:
		res, err = s.db.Exec(
			`UPDATE tokens SET downloads = ?, note = ? WHERE code = ?`,
			downloads, strings.TrimSpace(note), cleanCode,
		)
	}
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrTokenNotFound
	}
	return nil
}

func (s *Store) DeleteToken(code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := strings.ToUpper(strings.TrimSpace(code))
	_, err := s.db.Exec(`DELETE FROM tokens WHERE code = ?`, c)
	if err != nil {
		return err
	}
	// Also immediately invalidate active guest sessions bound to this revoked token
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE role = 'guest' AND code = ?`, c)
	return nil
}

// CleanupInactiveTokens removes all exhausted (used >= downloads) or expired tokens
// and invalidates their sessions. Returns the number of removed tokens.
func (s *Store) CleanupInactiveTokens() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT code, downloads, used, expires_at FROM tokens`)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	var toDelete []string
	for rows.Next() {
		var code, expStr string
		var dl, used int
		if rows.Scan(&code, &dl, &used, &expStr) == nil {
			expired := false
			if expStr != "" {
				if t, e := parseFlexibleTime(expStr); e == nil && now.After(t) {
					expired = true
				}
			}
			if expired || used >= dl {
				toDelete = append(toDelete, code)
			}
		}
	}
	_ = rows.Close()
	for _, c := range toDelete {
		_, _ = s.db.Exec(`DELETE FROM tokens WHERE code = ?`, c)
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE role = 'guest' AND code = ?`, c)
	}
	return len(toDelete), nil
}

// CheckTokenForImage checks whether a guest token can download cacheKey without mutating quota.
func (s *Store) CheckTokenForImage(code, cacheKey string) (isRetry bool, remaining int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.getTokenLocked(code)
	if err != nil {
		return false, 0, err
	}
	if t.IsExpired() {
		return false, 0, ErrTokenExpired
	}
	for _, img := range t.Images {
		if img == cacheKey {
			return true, maxInt(0, t.Downloads-t.Used), nil
		}
	}
	if t.Used >= t.Downloads {
		return false, 0, ErrTokenExhausted
	}
	return false, t.Downloads - t.Used, nil
}

// ConsumeTokenForImage atomically verifies and persists guest quota consumption in SQLite.
func (s *Store) ConsumeTokenForImage(code, cacheKey string) (isRetry bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.getTokenLocked(code)
	if err != nil {
		return false, err
	}
	if t.IsExpired() {
		return false, ErrTokenExpired
	}
	for _, img := range t.Images {
		if img == cacheKey {
			return true, nil
		}
	}
	if t.Used >= t.Downloads {
		return false, ErrTokenExhausted
	}
	t.Images = append(t.Images, cacheKey)
	t.Used++
	rawImages, _ := json.Marshal(t.Images)
	_, err = s.db.Exec(
		`UPDATE tokens SET used = ?, images = ? WHERE code = ?`,
		t.Used, string(rawImages), t.Code,
	)
	return false, err
}

// RefundTokenForImage restores 1 quota unit and removes cacheKey if an upstream pull failed mid-stream.
func (s *Store) RefundTokenForImage(code, cacheKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.getTokenLocked(code)
	if err != nil || t == nil {
		return
	}
	kept := make([]string, 0, len(t.Images))
	removed := false
	for _, img := range t.Images {
		if !removed && img == cacheKey {
			removed = true
			continue
		}
		kept = append(kept, img)
	}
	if !removed {
		return
	}
	if t.Used > 0 {
		t.Used--
	}
	rawImages, _ := json.Marshal(kept)
	_, _ = s.db.Exec(`UPDATE tokens SET used = ?, images = ? WHERE code = ?`, t.Used, string(rawImages), t.Code)
}

// --- Download Audit Logs & Stats ---

const maxLogRetention = 5000

func (s *Store) InsertDownloadLog(entry DownloadLog) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now()
	}
	_, _ = s.db.Exec(
		`INSERT INTO download_logs (actor_role, actor_id, client_ip, image, platform, bytes_sent, duration_ms, status, error_msg, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ActorRole, entry.ActorID, entry.ClientIP, entry.Image, entry.Platform,
		entry.BytesSent, entry.DurationMs, entry.Status, entry.ErrorMsg,
		entry.CreatedAt.UTC().Format(time.RFC3339),
	)
	s.addConfigCounterLocked("cum_downloads", 1)
	if entry.Status == "success" {
		s.addConfigCounterLocked("cum_success_downloads", 1)
	}
	if entry.BytesSent > 0 {
		s.addConfigCounterLocked("cum_bytes_sent", entry.BytesSent)
	}
	s.pruneOldLogsLocked(maxLogRetention)
}

func (s *Store) addConfigCounterLocked(key string, delta int64) {
	var curr int64
	if v, err := s.getConfigRaw(key); err == nil {
		curr, _ = strconv.ParseInt(v, 10, 64)
	}
	_ = s.setConfigRaw(key, strconv.FormatInt(curr+delta, 10))
}

func (s *Store) pruneOldLogsLocked(keep int) {
	if keep <= 0 {
		return
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM download_logs`).Scan(&total); err != nil || total <= keep {
		return
	}
	_, _ = s.db.Exec(
		`DELETE FROM download_logs WHERE id NOT IN (SELECT id FROM download_logs ORDER BY id DESC LIMIT ?)`,
		keep,
	)
}

func (s *Store) ListDownloadLogs(limit int) ([]DownloadLog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT id, actor_role, actor_id, client_ip, image, platform, bytes_sent, duration_ms, status, error_msg, created_at
		 FROM download_logs ORDER BY id DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DownloadLog, 0)
	for rows.Next() {
		var l DownloadLog
		var tsStr string
		if err := rows.Scan(&l.ID, &l.ActorRole, &l.ActorID, &l.ClientIP, &l.Image, &l.Platform, &l.BytesSent, &l.DurationMs, &l.Status, &l.ErrorMsg, &tsStr); err == nil {
			if t, err := parseFlexibleTime(tsStr); err == nil {
				l.CreatedAt = t
			}
			out = append(out, l)
		}
	}
	return out, nil
}

func (s *Store) GetStats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	var st Stats
	if v, err := s.getConfigRaw("total_visits"); err == nil {
		st.TotalVisits, _ = strconv.ParseInt(v, 10, 64)
	}
	var totalUsers, activeUsers sql.NullInt64
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&totalUsers)
	st.TotalUsers = totalUsers.Int64
	if uRows, err := s.db.Query(`SELECT enabled, expires_at FROM users`); err == nil {
		now := time.Now()
		for uRows.Next() {
			var en int
			var expStr string
			if uRows.Scan(&en, &expStr) == nil && en == 1 {
				expired := false
				if expStr != "" {
					if t, e := parseFlexibleTime(expStr); e == nil && now.After(t) {
						expired = true
					}
				}
				if !expired {
					activeUsers.Int64++
				}
			}
		}
		_ = uRows.Close()
	}
	st.ActiveUsers = activeUsers.Int64

	var totalTokens, totalUsed sql.NullInt64
	_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(used), 0) FROM tokens`).Scan(&totalTokens, &totalUsed)
	st.TotalTokens = totalTokens.Int64
	st.TotalUsed = totalUsed.Int64

	// Count active tokens (not exhausted and not expired)
	rows, err := s.db.Query(`SELECT downloads, used, expires_at FROM tokens`)
	if err == nil {
		now := time.Now()
		for rows.Next() {
			var dl, used int
			var expStr string
			if rows.Scan(&dl, &used, &expStr) == nil {
				expired := false
				if expStr != "" {
					if t, e := parseFlexibleTime(expStr); e == nil && now.After(t) {
						expired = true
					}
				}
				if !expired && used < dl {
					st.ActiveTokens++
				}
			}
		}
		_ = rows.Close()
	}

	if v, err := s.getConfigRaw("cum_downloads"); err == nil {
		st.TotalDownloads, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, err := s.getConfigRaw("cum_success_downloads"); err == nil {
		st.SuccessDownloads, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, err := s.getConfigRaw("cum_bytes_sent"); err == nil {
		st.TotalBytes, _ = strconv.ParseInt(v, 10, 64)
	}
	return st
}

func scanTokenRow(rows *sql.Rows) (*GuestToken, error) {
	var t GuestToken
	var imagesStr, noteStr, expStr, createdStr string
	if err := rows.Scan(&t.Code, &t.Downloads, &t.Used, &imagesStr, &noteStr, &expStr, &createdStr); err != nil {
		return nil, err
	}
	if imagesStr != "" {
		_ = json.Unmarshal([]byte(imagesStr), &t.Images)
	}
	if t.Images == nil {
		t.Images = []string{}
	}
	t.Note = noteStr
	if expStr != "" {
		if exp, err := parseFlexibleTime(expStr); err == nil {
			t.ExpiresAt = &exp
		}
	}
	if cr, err := parseFlexibleTime(createdStr); err == nil {
		t.CreatedAt = cr
	}
	return &t, nil
}

func parseFlexibleTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	layouts := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, nil
		}
	}
	// Go's time.Time.String() format produced by older SQLite driver inserts
	if idx := strings.Index(raw, " m=+"); idx > 0 {
		trimmed := raw[:idx]
		if t, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", trimmed); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized time format: %s", raw)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
