package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTokenPersistenceAcrossRestart(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "test_fetcher.db")
	st, err := Open(dbFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	batch, err := st.CreateTokensBatch(2, 1, 24, "test-user")
	if err != nil || len(batch) != 2 {
		t.Fatalf("create batch failed: %v len=%d", err, len(batch))
	}
	code1 := batch[0].Code
	code2 := batch[1].Code

	// First consume deducts quota
	retry, err := st.ConsumeTokenForImage(code1, "nginx:alpine|linux/amd64")
	if err != nil || retry {
		t.Fatalf("first consume failed: retry=%v err=%v", retry, err)
	}
	// Same image retry must succeed without deducting again
	retry, err = st.ConsumeTokenForImage(code1, "nginx:alpine|linux/amd64")
	if err != nil || !retry {
		t.Fatalf("same-image retry expected true: retry=%v err=%v", retry, err)
	}
	// Different image must fail (quota exhausted)
	if _, err := st.ConsumeTokenForImage(code1, "redis:7|linux/amd64"); err != ErrTokenExhausted {
		t.Fatalf("expected ErrTokenExhausted, got %v", err)
	}

	// Revoke code2
	if err := st.DeleteToken(code2); err != nil {
		t.Fatalf("delete token: %v", err)
	}
	st.IncrementVisits()
	_ = st.Close()

	// Re-open DB simulating service restart: quota and deletion MUST persist!
	st2, err := Open(dbFile)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer st2.Close()

	tok1, err := st2.GetToken(code1)
	if err != nil || tok1.Used != 1 {
		t.Fatalf("expected persisted used=1 after restart, got tok=%+v err=%v", tok1, err)
	}
	if _, err := st2.GetToken(code2); err != ErrTokenNotFound {
		t.Fatalf("expected deleted token to stay deleted after restart, got err=%v", err)
	}
	if st2.GetStats().TotalVisits != 1 {
		t.Fatalf("expected total_visits=1 after restart, got %d", st2.GetStats().TotalVisits)
	}

	// Revoking session bound to deleted token returns ErrTokenNotFound without panic
	sess, err := st2.CreateSession("guest", code1, time.Hour)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, ok := st2.GetSession(sess.ID); !ok {
		t.Fatalf("expected valid session")
	}
	_ = st2.DeleteToken(code1)
	if _, ok := st2.GetSession(sess.ID); ok {
		t.Fatalf("expected session invalidated when token revoked")
	}

	// Test CleanupInactiveTokens removes exhausted tokens while keeping active ones
	b2, err := st2.CreateTokensBatch(2, 1, 0, "cleanup-test")
	if err != nil {
		t.Fatalf("batch2: %v", err)
	}
	_, _ = st2.ConsumeTokenForImage(b2[0].Code, "alpine:3.20")
	removed, err := st2.CleanupInactiveTokens()
	if err != nil || removed != 1 {
		t.Fatalf("expected 1 inactive token cleaned, got removed=%d err=%v", removed, err)
	}
	if _, err := st2.GetToken(b2[1].Code); err != nil {
		t.Fatalf("expected active token %s to remain, got err=%v", b2[1].Code, err)
	}

	// Test UpdateTokenQuota renewal modes (extend, never)
	if err := st2.UpdateTokenQuota(b2[1].Code, 5, "renewed", "extend", 48); err != nil {
		t.Fatalf("update extend failed: %v", err)
	}
	rtok, err := st2.GetToken(b2[1].Code)
	if err != nil || rtok.Downloads != 5 || rtok.Note != "renewed" || rtok.ExpiresAt == nil || rtok.ExpiresAt.Before(time.Now().Add(47*time.Hour)) {
		t.Fatalf("expected renewed token with ~48h expiry, got %+v err=%v", rtok, err)
	}
	if err := st2.UpdateTokenQuota(b2[1].Code, 6, "permanent", "never", 0); err != nil {
		t.Fatalf("update never failed: %v", err)
	}
	ptok, err := st2.GetToken(b2[1].Code)
	if err != nil || ptok.Downloads != 6 || ptok.ExpiresAt != nil {
		t.Fatalf("expected permanent token with nil ExpiresAt, got %+v err=%v", ptok, err)
	}

	// Test cumulative stats persist even after pruning old download_logs rows
	for i := 0; i < 5; i++ {
		st2.InsertDownloadLog(DownloadLog{
			ActorRole: "admin", ActorID: "admin", ClientIP: "127.0.0.1",
			Image: "alpine:3.20", BytesSent: 1000, Status: "success",
		})
	}
	st2.mu.Lock()
	st2.pruneOldLogsLocked(2)
	st2.mu.Unlock()
	logs, err := st2.ListDownloadLogs(10)
	if err != nil || len(logs) != 2 {
		t.Fatalf("expected 2 retained logs after prune, got %d err=%v", len(logs), err)
	}
	stats := st2.GetStats()
	if stats.TotalDownloads != 5 || stats.SuccessDownloads != 5 || stats.TotalBytes != 5000 {
		t.Fatalf("expected cumulative stats preserved after prune (5/5/5000), got %+v", stats)
	}
}

func TestMultiUserRBACAndMigration(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "test_users.db")
	st, err := Open(dbFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer st.Close()

	// Default admin must be auto-migrated to super_admin in users table
	adm, err := st.GetUserByUsername("admin")
	if err != nil || adm.Role != RoleSuperAdmin || !adm.Enabled || adm.APIToken == "" {
		t.Fatalf("expected migrated super_admin, got %+v err=%v", adm, err)
	}
	// Guardrail: cannot delete or disable last super_admin
	if err := st.DeleteUser(adm.ID); err != ErrLastSuperAdmin {
		t.Fatalf("expected ErrLastSuperAdmin on delete, got %v", err)
	}
	if err := st.UpdateUser(UpdateUserParams{ID: adm.ID, Role: RoleSuperAdmin, Enabled: false}); err != ErrLastSuperAdmin {
		t.Fatalf("expected ErrLastSuperAdmin on disable, got %v", err)
	}

	// Create operator and member with quota=1
	op, err := st.CreateUser("ops_zhang", "pass1234", RoleOperator, 0, 0, "ops team")
	if err != nil || op.Role != RoleOperator {
		t.Fatalf("create operator failed: %+v err=%v", op, err)
	}
	mem, err := st.CreateUser("dev_li", "pass1234", RoleMember, 1, 24, "dev member")
	if err != nil || mem.Role != RoleMember || mem.QuotaLimit != 1 {
		t.Fatalf("create member failed: %+v err=%v", mem, err)
	}
	// Duplicate username rejected (case-insensitive)
	if _, err := st.CreateUser("DEV_LI", "pass1234", RoleMember, 0, 0, ""); err != ErrUserExists {
		t.Fatalf("expected ErrUserExists, got %v", err)
	}

	// API token lookup & rotation
	foundByTok, err := st.GetUserByAPIToken(mem.APIToken)
	if err != nil || foundByTok.Username != "dev_li" {
		t.Fatalf("lookup by api token failed: %+v err=%v", foundByTok, err)
	}
	newTok, err := st.RotateUserAPIToken("dev_li")
	if err != nil || newTok == mem.APIToken {
		t.Fatalf("rotate token failed: %s err=%v", newTok, err)
	}
	if _, err := st.GetUserByAPIToken(mem.APIToken); err != ErrUserNotFound {
		t.Fatalf("expected old api token invalidated")
	}

	// Quota enforcement on member
	if err := st.ConsumeUserQuota("dev_li"); err != nil {
		t.Fatalf("first consume should succeed: %v", err)
	}
	if _, err := st.CheckUserQuota("dev_li"); err != ErrUserQuotaExhausted {
		t.Fatalf("expected ErrUserQuotaExhausted after 1/1, got %v", err)
	}

	// Reset quota & disable user invalidates session
	sess, _ := st.CreateSession(RoleMember, "dev_li", time.Hour)
	if err := st.UpdateUser(UpdateUserParams{
		ID: mem.ID, Role: RoleMember, Enabled: false, QuotaLimit: 5, ResetUsed: true, ExpireMode: "never", Note: "paused",
	}); err != nil {
		t.Fatalf("update user failed: %v", err)
	}
	if _, ok := st.GetSession(sess.ID); ok {
		t.Fatalf("expected member session revoked when disabled")
	}

	// Change own password
	if err := st.ChangeOwnPassword("ops_zhang", "wrong", "newpass123"); err != ErrInvalidPassword {
		t.Fatalf("expected ErrInvalidPassword, got %v", err)
	}
	if err := st.ChangeOwnPassword("ops_zhang", "pass1234", "newpass123"); err != nil {
		t.Fatalf("change own password failed: %v", err)
	}

	// Test fair member retry & refund + registry creds + DB online backup
	m2, err := st.CreateUser("dev_fair", "pass1234", RoleMember, 1, 0, "fair test")
	if err != nil {
		t.Fatalf("create dev_fair: %v", err)
	}
	isRetry, err := st.ConsumeUserQuotaForImage(m2.Username, "nginx:1.27-alpine|linux/amd64")
	if err != nil || isRetry {
		t.Fatalf("first member consume failed: retry=%v err=%v", isRetry, err)
	}
	// Same image must allow free retry even when 1/1 quota reached
	if _, retryChk, err := st.CheckUserQuotaForImage(m2.Username, "nginx:1.27-alpine|linux/amd64"); err != nil || !retryChk {
		t.Fatalf("expected free member retry, got retry=%v err=%v", retryChk, err)
	}
	// Different image blocked
	if _, _, err := st.CheckUserQuotaForImage(m2.Username, "redis:7|linux/amd64"); err != ErrUserQuotaExhausted {
		t.Fatalf("expected ErrUserQuotaExhausted for new image, got %v", err)
	}
	// Refund restores quota to 0
	st.RefundUserQuotaForImage(m2.Username, "nginx:1.27-alpine|linux/amd64")
	uAfter, _ := st.GetUserByUsername(m2.Username)
	if uAfter.QuotaUsed != 0 || len(uAfter.UnlockedImages) != 0 {
		t.Fatalf("expected refund to restore used=0 unlocked=[], got used=%d unlocked=%v", uAfter.QuotaUsed, uAfter.UnlockedImages)
	}

	// Test RegistryCreds upsert/lookup/delete
	cred, err := st.UpsertRegistryCred("docker.io", "myhubuser", "dckr_pat_xxx", "Docker Hub PAT")
	if err != nil || cred.RegistryHost != "index.docker.io" {
		t.Fatalf("upsert docker hub cred failed: %+v err=%v", cred, err)
	}
	hu, hs, ok := st.GetDockerHubCred()
	if !ok || hu != "myhubuser" || hs != "dckr_pat_xxx" {
		t.Fatalf("GetDockerHubCred failed: %q %q %v", hu, hs, ok)
	}
	if err := st.DeleteRegistryCred(cred.ID); err != nil {
		t.Fatalf("delete cred failed: %v", err)
	}

	// Test online DB backup via VACUUM INTO
	bakPath := filepath.Join(t.TempDir(), "snap.db")
	if err := st.BackupTo(bakPath); err != nil {
		t.Fatalf("BackupTo failed: %v", err)
	}
}
