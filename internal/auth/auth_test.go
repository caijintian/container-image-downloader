package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestPasswordHashAndLegacyCompat(t *testing.T) {
	// Legacy plaintext compatibility
	ok, upgrade := VerifyPassword("oldpass123", "oldpass123")
	if !ok || !upgrade {
		t.Fatalf("expected legacy plaintext match with needsUpgrade=true, got ok=%v upgrade=%v", ok, upgrade)
	}
	ok, _ = VerifyPassword("wrong", "oldpass123")
	if ok {
		t.Fatalf("expected legacy plaintext mismatch")
	}

	// Hashed password verification
	h := HashPassword("s3curePass!")
	ok, upgrade = VerifyPassword("s3curePass!", h)
	if !ok || upgrade {
		t.Fatalf("expected hashed password match with needsUpgrade=false, got ok=%v upgrade=%v", ok, upgrade)
	}
	ok, _ = VerifyPassword("wrongPass", h)
	if ok {
		t.Fatalf("expected wrong password to fail")
	}
}

func TestShareLinkSignVerify(t *testing.T) {
	secret := GenerateRandomHex(32)
	exp := time.Now().Add(time.Hour).Unix()
	sig := SignShareLink(secret, "nginx:1.27", "linux/amd64", exp)

	if ok, msg := VerifyShareLink(secret, "nginx:1.27", "linux/amd64", strconv.FormatInt(exp, 10), sig); !ok {
		t.Fatalf("valid share link rejected: %s", msg)
	}
	// Tampered image must fail
	if ok, _ := VerifyShareLink(secret, "alpine:latest", "linux/amd64", strconv.FormatInt(exp, 10), sig); ok {
		t.Fatalf("tampered image unexpectedly accepted")
	}
	// Expired link must fail
	pastExp := time.Now().Add(-time.Minute).Unix()
	pastSig := SignShareLink(secret, "nginx:1.27", "linux/amd64", pastExp)
	if ok, _ := VerifyShareLink(secret, "nginx:1.27", "linux/amd64", strconv.FormatInt(pastExp, 10), pastSig); ok {
		t.Fatalf("expired share link unexpectedly accepted")
	}
	// Permanent link (exp=0) must pass
	permSig := SignShareLink(secret, "nginx:1.27", "", 0)
	if ok, msg := VerifyShareLink(secret, "nginx:1.27", "", "0", permSig); !ok {
		t.Fatalf("permanent link rejected: %s", msg)
	}
}

func TestRateLimiter(t *testing.T) {
	rl := NewLoginRateLimiter(2, time.Minute)
	if !rl.Allow("1.2.3.4") {
		t.Fatalf("should allow before failures")
	}
	rl.RecordFailure("1.2.3.4")
	rl.RecordFailure("1.2.3.4")
	if rl.Allow("1.2.3.4") {
		t.Fatalf("should block after 2 failures")
	}
	rl.Reset("1.2.3.4")
	if !rl.Allow("1.2.3.4") {
		t.Fatalf("should allow after reset")
	}
}
