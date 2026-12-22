package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"container-image-downloader/internal/store"
)

func (s *Server) usersHandler(w http.ResponseWriter, r *http.Request) {
	sess, _ := s.getSession(r)

	switch r.Method {
	case http.MethodGet:
		list, err := s.store.ListUsers()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, list)

	case http.MethodPost:
		var body struct {
			Username    string `json:"username"`
			Password    string `json:"password"`
			Role        string `json:"role"`
			QuotaLimit  int    `json:"quota_limit"`
			ExpireHours int    `json:"expire_hours"`
			Note        string `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求参数解析失败"})
			return
		}
		u, err := s.store.CreateUser(body.Username, body.Password, body.Role, body.QuotaLimit, body.ExpireHours, body.Note)
		if err != nil {
			status := http.StatusBadRequest
			if err == store.ErrUserExists {
				status = http.StatusConflict
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "user": u})

	case http.MethodPut:
		var body struct {
			ID          int64  `json:"id"`
			Role        string `json:"role"`
			Enabled     bool   `json:"enabled"`
			QuotaLimit  int    `json:"quota_limit"`
			ResetUsed   bool   `json:"reset_used"`
			ExpireMode  string `json:"expire_mode"`
			ExpireHours int    `json:"expire_hours"`
			Note        string `json:"note"`
			Password    string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求参数解析失败"})
			return
		}
		target, err := s.store.GetUserByID(body.ID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		if strings.EqualFold(target.Username, sess.Code) && (!body.Enabled || store.NormalizeRole(body.Role) != store.RoleSuperAdmin) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "不能禁用或降级当前正在登录的超级管理员账号"})
			return
		}
		err = s.store.UpdateUser(store.UpdateUserParams{
			ID:           body.ID,
			Role:         body.Role,
			Enabled:      body.Enabled,
			QuotaLimit:   body.QuotaLimit,
			ResetUsed:    body.ResetUsed,
			ExpireMode:   body.ExpireMode,
			ExpireHours:  body.ExpireHours,
			Note:         body.Note,
			NewPlainPass: body.Password,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	case http.MethodDelete:
		id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("id")), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的用户 ID"})
			return
		}
		target, err := s.store.GetUserByID(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		if strings.EqualFold(target.Username, sess.Code) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "不能删除当前正在登录的账号"})
			return
		}
		if err := s.store.DeleteUser(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
	}
}

func (s *Server) kickUserHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	sess, _ := s.getSession(r)
	id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的用户 ID"})
		return
	}
	target, err := s.store.GetUserByID(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if strings.EqualFold(target.Username, sess.Code) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "不能强制下线当前自己的登录会话"})
		return
	}
	if err := s.store.KickUserSessions(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

func (s *Server) myLogsHandler(w http.ResponseWriter, r *http.Request) {
	sess, _ := s.getSession(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 80
	}
	logs, err := s.store.ListDownloadLogsByActor(sess.Code, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) changePasswordHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	sess, _ := s.getSession(r)
	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数解析失败"})
		return
	}
	if err := s.store.ChangeOwnPassword(sess.Code, body.OldPassword, body.NewPassword); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "relogin": true})
}

func (s *Server) rotateMyTokenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	sess, _ := s.getSession(r)
	newTok, err := s.store.RotateUserAPIToken(sess.Code)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "api_token": newTok})
}
