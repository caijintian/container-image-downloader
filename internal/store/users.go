package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"container-image-downloader/internal/auth"
)

var usernameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._@-]{1,47}$`)

func ValidateUsername(username string) (string, error) {
	u := strings.TrimSpace(username)
	if !usernameRe.MatchString(u) {
		return "", errors.New("用户名需为 2-48 位字母、数字、点、下划线、@ 或中划线，且以字母或数字开头")
	}
	return u, nil
}

func (s *Store) ListUsers() ([]User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, username, password_hash, role, enabled, quota_limit, quota_used, unlocked_images, expires_at, api_token, note, created_at, last_login_at
		 FROM users ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]User, 0)
	for rows.Next() {
		u, err := scanUserRow(rows)
		if err == nil {
			list = append(list, *u)
		}
	}
	return list, nil
}

func (s *Store) GetUserByID(id int64) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getUserByIDLocked(id)
}

func (s *Store) getUserByIDLocked(id int64) (*User, error) {
	row := s.db.QueryRow(
		`SELECT id, username, password_hash, role, enabled, quota_limit, quota_used, unlocked_images, expires_at, api_token, note, created_at, last_login_at
		 FROM users WHERE id = ?`, id,
	)
	return scanUserSingle(row)
}

func (s *Store) GetUserByUsername(username string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getUserByUsernameLocked(username)
}

func (s *Store) getUserByUsernameLocked(username string) (*User, error) {
	row := s.db.QueryRow(
		`SELECT id, username, password_hash, role, enabled, quota_limit, quota_used, unlocked_images, expires_at, api_token, note, created_at, last_login_at
		 FROM users WHERE LOWER(username) = LOWER(?)`, strings.TrimSpace(username),
	)
	return scanUserSingle(row)
}

func (s *Store) GetUserByAPIToken(token string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil, ErrUserNotFound
	}
	row := s.db.QueryRow(
		`SELECT id, username, password_hash, role, enabled, quota_limit, quota_used, unlocked_images, expires_at, api_token, note, created_at, last_login_at
		 FROM users WHERE api_token = ?`, tok,
	)
	return scanUserSingle(row)
}

func (s *Store) CreateUser(username, plainPass, role string, quotaLimit int, expireHours int, note string) (*User, error) {
	cleanUser, err := ValidateUsername(username)
	if err != nil {
		return nil, err
	}
	if len(plainPass) < 6 {
		return nil, errors.New("初始密码长度至少 6 位")
	}
	nr := NormalizeRole(role)
	if !IsValidUserRole(nr) {
		return nil, errors.New("无效的用户角色，可选: super_admin / operator / member")
	}
	if quotaLimit < 0 {
		quotaLimit = 0
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.getUserByUsernameLocked(cleanUser); err == nil {
		return nil, ErrUserExists
	}

	var expPtr *time.Time
	expStr := ""
	if expireHours > 0 {
		t := time.Now().Add(time.Duration(expireHours) * time.Hour)
		expPtr = &t
		expStr = t.UTC().Format(time.RFC3339)
	}
	now := time.Now()
	apiToken := auth.GenerateRandomHex(16)
	hash := auth.HashPassword(plainPass)
	res, err := s.db.Exec(
		`INSERT INTO users (username, password_hash, role, enabled, quota_limit, quota_used, expires_at, api_token, note, created_at, last_login_at)
		 VALUES (?, ?, ?, 1, ?, 0, ?, ?, ?, ?, '')`,
		cleanUser, hash, nr, quotaLimit, expStr, apiToken, strings.TrimSpace(note), now.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{
		ID:           id,
		Username:     cleanUser,
		PasswordHash: hash,
		Role:         nr,
		Enabled:      true,
		QuotaLimit:   quotaLimit,
		QuotaUsed:    0,
		ExpiresAt:    expPtr,
		APIToken:     apiToken,
		Note:         strings.TrimSpace(note),
		CreatedAt:    now,
	}, nil
}

type UpdateUserParams struct {
	ID           int64
	Role         string
	Enabled      bool
	QuotaLimit   int
	ResetUsed    bool
	ExpireMode   string // keep | extend | never
	ExpireHours  int
	Note         string
	NewPlainPass string
}

func (s *Store) UpdateUser(p UpdateUserParams) error {
	nr := NormalizeRole(p.Role)
	if !IsValidUserRole(nr) {
		return errors.New("无效的用户角色")
	}
	if p.NewPlainPass != "" && len(p.NewPlainPass) < 6 {
		return errors.New("新密码长度至少 6 位")
	}
	if p.QuotaLimit < 0 {
		p.QuotaLimit = 0
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := s.getUserByIDLocked(p.ID)
	if err != nil {
		return err
	}

	// Prevent disabling or demoting the last active super_admin
	if existing.Role == RoleSuperAdmin && existing.Enabled && (nr != RoleSuperAdmin || !p.Enabled) {
		if s.countActiveSuperAdminsLocked() <= 1 {
			return ErrLastSuperAdmin
		}
	}

	expStr := ""
	if existing.ExpiresAt != nil {
		expStr = existing.ExpiresAt.UTC().Format(time.RFC3339)
	}
	switch strings.ToLower(strings.TrimSpace(p.ExpireMode)) {
	case "never":
		expStr = ""
	case "extend":
		hrs := p.ExpireHours
		if hrs < 1 {
			hrs = 24
		}
		base := time.Now()
		if existing.ExpiresAt != nil && existing.ExpiresAt.After(base) {
			base = *existing.ExpiresAt
		}
		expStr = base.Add(time.Duration(hrs) * time.Hour).UTC().Format(time.RFC3339)
	}

	passHash := existing.PasswordHash
	if p.NewPlainPass != "" {
		passHash = auth.HashPassword(p.NewPlainPass)
	}
	usedVal := existing.QuotaUsed
	unlockedStr := "[]"
	if existing.UnlockedImages != nil {
		if b, e := json.Marshal(existing.UnlockedImages); e == nil {
			unlockedStr = string(b)
		}
	}
	if p.ResetUsed {
		usedVal = 0
		unlockedStr = "[]"
	}
	enInt := 0
	if p.Enabled {
		enInt = 1
	}

	_, err = s.db.Exec(
		`UPDATE users SET role = ?, enabled = ?, quota_limit = ?, quota_used = ?, unlocked_images = ?, expires_at = ?, note = ?, password_hash = ? WHERE id = ?`,
		nr, enInt, p.QuotaLimit, usedVal, unlockedStr, expStr, strings.TrimSpace(p.Note), passHash, p.ID,
	)
	if err != nil {
		return err
	}

	// If disabled, role changed, or password reset -> invalidate existing sessions immediately
	if !p.Enabled || nr != existing.Role || p.NewPlainPass != "" {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE role != 'guest' AND LOWER(code) = LOWER(?)`, existing.Username)
	}
	return nil
}

func (s *Store) DeleteUser(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := s.getUserByIDLocked(id)
	if err != nil {
		return err
	}
	if existing.Role == RoleSuperAdmin && existing.Enabled && s.countActiveSuperAdminsLocked() <= 1 {
		return ErrLastSuperAdmin
	}
	if _, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, id); err != nil {
		return err
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE role != 'guest' AND LOWER(code) = LOWER(?)`, existing.Username)
	return nil
}

func (s *Store) KickUserSessions(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.getUserByIDLocked(id)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM sessions WHERE role != 'guest' AND LOWER(code) = LOWER(?)`, existing.Username)
	return err
}

func (s *Store) ChangeOwnPassword(username, oldPass, newPass string) error {
	if len(newPass) < 6 {
		return errors.New("新密码长度至少 6 位")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.getUserByUsernameLocked(username)
	if err != nil {
		return err
	}
	ok, _ := auth.VerifyPassword(oldPass, u.PasswordHash)
	if !ok {
		return ErrInvalidPassword
	}
	newHash := auth.HashPassword(newPass)
	if _, err := s.db.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, newHash, u.ID); err != nil {
		return err
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE role != 'guest' AND LOWER(code) = LOWER(?)`, u.Username)
	return nil
}

func (s *Store) RotateUserAPIToken(username string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.getUserByUsernameLocked(username)
	if err != nil {
		return "", err
	}
	newTok := auth.GenerateRandomHex(16)
	if _, err := s.db.Exec(`UPDATE users SET api_token = ? WHERE id = ?`, newTok, u.ID); err != nil {
		return "", err
	}
	return newTok, nil
}

func (s *Store) UpgradeUserPasswordHash(username, plain string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`UPDATE users SET password_hash = ? WHERE LOWER(username) = LOWER(?)`, auth.HashPassword(plain), strings.TrimSpace(username))
}

func (s *Store) TouchUserLastLogin(username string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`UPDATE users SET last_login_at = ? WHERE LOWER(username) = LOWER(?)`, time.Now().UTC().Format(time.RFC3339), strings.TrimSpace(username))
}

func (s *Store) CheckUserQuota(username string) (*User, error) {
	u, _, err := s.CheckUserQuotaForImage(username, "")
	return u, err
}

func (s *Store) CheckUserQuotaForImage(username, cacheKey string) (*User, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.getUserByUsernameLocked(username)
	if err != nil {
		return nil, false, err
	}
	if !u.Enabled {
		return nil, false, ErrUserDisabled
	}
	if u.IsExpired() {
		return nil, false, ErrUserExpired
	}
	if cacheKey != "" && u.Role == RoleMember {
		for _, img := range u.UnlockedImages {
			if img == cacheKey {
				return u, true, nil
			}
		}
	}
	if u.Role == RoleMember && u.QuotaLimit > 0 && u.QuotaUsed >= u.QuotaLimit {
		return nil, false, ErrUserQuotaExhausted
	}
	return u, false, nil
}

func (s *Store) ConsumeUserQuota(username string) error {
	_, err := s.ConsumeUserQuotaForImage(username, "")
	return err
}

func (s *Store) ConsumeUserQuotaForImage(username, cacheKey string) (isRetry bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.getUserByUsernameLocked(username)
	if err != nil {
		return false, err
	}
	if !u.Enabled {
		return false, ErrUserDisabled
	}
	if u.IsExpired() {
		return false, ErrUserExpired
	}
	if cacheKey != "" && u.Role == RoleMember {
		for _, img := range u.UnlockedImages {
			if img == cacheKey {
				return true, nil
			}
		}
	}
	if u.Role == RoleMember && u.QuotaLimit > 0 && u.QuotaUsed >= u.QuotaLimit {
		return false, ErrUserQuotaExhausted
	}
	imgs := u.UnlockedImages
	if cacheKey != "" && u.Role == RoleMember {
		imgs = append(imgs, cacheKey)
		if len(imgs) > 200 {
			imgs = imgs[len(imgs)-200:]
		}
	}
	rawImgs, _ := json.Marshal(imgs)
	_, err = s.db.Exec(
		`UPDATE users SET quota_used = quota_used + 1, unlocked_images = ? WHERE id = ?`,
		string(rawImgs), u.ID,
	)
	return false, err
}

// RefundUserQuotaForImage rolls back a freshly consumed member quota unit if upstream pull failed mid-stream.
func (s *Store) RefundUserQuotaForImage(username, cacheKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.getUserByUsernameLocked(username)
	if err != nil || u == nil {
		return
	}
	newUsed := u.QuotaUsed
	if newUsed > 0 {
		newUsed--
	}
	kept := make([]string, 0, len(u.UnlockedImages))
	removed := false
	for _, img := range u.UnlockedImages {
		if !removed && cacheKey != "" && img == cacheKey {
			removed = true
			continue
		}
		kept = append(kept, img)
	}
	rawImgs, _ := json.Marshal(kept)
	_, _ = s.db.Exec(`UPDATE users SET quota_used = ?, unlocked_images = ? WHERE id = ?`, newUsed, string(rawImgs), u.ID)
}

func (s *Store) ListDownloadLogsByActor(actorID string, limit int) ([]DownloadLog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	rows, err := s.db.Query(
		`SELECT id, actor_role, actor_id, client_ip, image, platform, bytes_sent, duration_ms, status, error_msg, created_at
		 FROM download_logs WHERE LOWER(actor_id) = LOWER(?) ORDER BY id DESC LIMIT ?`,
		strings.TrimSpace(actorID), limit,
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

func (s *Store) countActiveSuperAdminsLocked() int {
	var cnt int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role = ? AND enabled = 1`, RoleSuperAdmin).Scan(&cnt)
	return cnt
}

func scanUserSingle(row *sql.Row) (*User, error) {
	var u User
	var enInt int
	var unlockedStr, expStr, createdStr, lastLoginStr string
	err := row.Scan(
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &enInt,
		&u.QuotaLimit, &u.QuotaUsed, &unlockedStr, &expStr, &u.APIToken, &u.Note, &createdStr, &lastLoginStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, err
	}
	return hydrateUser(&u, enInt, unlockedStr, expStr, createdStr, lastLoginStr), nil
}

func scanUserRow(rows *sql.Rows) (*User, error) {
	var u User
	var enInt int
	var unlockedStr, expStr, createdStr, lastLoginStr string
	err := rows.Scan(
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &enInt,
		&u.QuotaLimit, &u.QuotaUsed, &unlockedStr, &expStr, &u.APIToken, &u.Note, &createdStr, &lastLoginStr,
	)
	if err != nil {
		return nil, err
	}
	return hydrateUser(&u, enInt, unlockedStr, expStr, createdStr, lastLoginStr), nil
}

func hydrateUser(u *User, enInt int, unlockedStr, expStr, createdStr, lastLoginStr string) *User {
	u.Role = NormalizeRole(u.Role)
	if u.Role == "" {
		u.Role = RoleMember
	}
	u.Enabled = enInt == 1
	if unlockedStr != "" {
		_ = json.Unmarshal([]byte(unlockedStr), &u.UnlockedImages)
	}
	if u.UnlockedImages == nil {
		u.UnlockedImages = []string{}
	}
	if expStr != "" {
		if t, err := parseFlexibleTime(expStr); err == nil {
			u.ExpiresAt = &t
		}
	}
	if cr, err := parseFlexibleTime(createdStr); err == nil {
		u.CreatedAt = cr
	}
	if lastLoginStr != "" {
		if ll, err := parseFlexibleTime(lastLoginStr); err == nil {
			u.LastLoginAt = &ll
		}
	}
	return u
}
