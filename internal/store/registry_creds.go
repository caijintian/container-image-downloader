package store

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
)

var registryHostRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,120}(:[0-9]{1,5})?$`)

type RegistryCred struct {
	ID           int64     `json:"id"`
	RegistryHost string    `json:"registry_host"`
	Username     string    `json:"username"`
	Secret       string    `json:"-"`
	HasSecret    bool      `json:"has_secret"`
	Note         string    `json:"note"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func NormalizeRegistryHost(host string) (string, error) {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	h = strings.TrimSuffix(h, "/")
	if idx := strings.Index(h, "/"); idx > 0 {
		h = h[:idx]
	}
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "docker.io" || h == "registry-1.docker.io" || h == "hub.docker.com" {
		h = "index.docker.io"
	}
	if h == "" || !registryHostRe.MatchString(h) {
		return "", errors.New("仓库域名格式不合法，例如 index.docker.io、ghcr.io 或 harbor.01.com:8443")
	}
	return h, nil
}

func (s *Store) ListRegistryCreds() ([]RegistryCred, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listRegistryCredsLocked()
}

func (s *Store) listRegistryCredsLocked() ([]RegistryCred, error) {
	rows, err := s.db.Query(
		`SELECT id, registry_host, username, secret, note, updated_at FROM registry_creds ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RegistryCred, 0)
	for rows.Next() {
		var rc RegistryCred
		var tsStr string
		if err := rows.Scan(&rc.ID, &rc.RegistryHost, &rc.Username, &rc.Secret, &rc.Note, &tsStr); err == nil {
			rc.HasSecret = rc.Secret != ""
			if t, e := parseFlexibleTime(tsStr); e == nil {
				rc.UpdatedAt = t
			}
			out = append(out, rc)
		}
	}
	return out, nil
}

func (s *Store) UpsertRegistryCred(host, username, secret, note string) (*RegistryCred, error) {
	normHost, err := NormalizeRegistryHost(host)
	if err != nil {
		return nil, err
	}
	user := strings.TrimSpace(username)
	sec := strings.TrimSpace(secret)
	if user == "" {
		return nil, errors.New("仓库用户名不能为空")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var existingID int64
	var existingSecret string
	err = s.db.QueryRow(
		`SELECT id, secret FROM registry_creds WHERE LOWER(registry_host) = LOWER(?)`, normHost,
	).Scan(&existingID, &existingSecret)

	now := time.Now()
	nowISO := now.UTC().Format(time.RFC3339)

	if err == nil {
		if sec == "" {
			sec = existingSecret
		}
		if sec == "" {
			return nil, errors.New("密码或访问令牌不能为空")
		}
		_, err = s.db.Exec(
			`UPDATE registry_creds SET username = ?, secret = ?, note = ?, updated_at = ? WHERE id = ?`,
			user, sec, strings.TrimSpace(note), nowISO, existingID,
		)
		if err != nil {
			return nil, err
		}
		return &RegistryCred{
			ID:           existingID,
			RegistryHost: normHost,
			Username:     user,
			Secret:       sec,
			HasSecret:    true,
			Note:         strings.TrimSpace(note),
			UpdatedAt:    now,
		}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if sec == "" {
		return nil, errors.New("新增仓库凭据时密码或访问令牌不能为空")
	}
	res, err := s.db.Exec(
		`INSERT INTO registry_creds (registry_host, username, secret, note, updated_at) VALUES (?, ?, ?, ?, ?)`,
		normHost, user, sec, strings.TrimSpace(note), nowISO,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &RegistryCred{
		ID:           id,
		RegistryHost: normHost,
		Username:     user,
		Secret:       sec,
		HasSecret:    true,
		Note:         strings.TrimSpace(note),
		UpdatedAt:    now,
	}, nil
}

func (s *Store) DeleteRegistryCred(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM registry_creds WHERE id = ?`, id)
	return err
}

func (s *Store) GetDockerHubCred() (username, secret string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.db.QueryRow(
		`SELECT username, secret FROM registry_creds WHERE LOWER(registry_host) = 'index.docker.io' LIMIT 1`,
	).Scan(&username, &secret)
	if err != nil || username == "" || secret == "" {
		return "", "", false
	}
	return username, secret, true
}
