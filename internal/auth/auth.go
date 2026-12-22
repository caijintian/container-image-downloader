package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const hashPrefix = "sha256$"
const hashRounds = 12000

// HashPassword produces a salted stretched SHA-256 password hash using stdlib only.
func HashPassword(plain string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	saltHex := hex.EncodeToString(salt)
	dk := stretch(plain, salt)
	return fmt.Sprintf("%s%d$%s$%s", hashPrefix, hashRounds, saltHex, hex.EncodeToString(dk))
}

func stretch(plain string, salt []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(plain))
	acc := mac.Sum(nil)
	for i := 1; i < hashRounds; i++ {
		h := hmac.New(sha256.New, salt)
		h.Write(acc)
		h.Write([]byte(plain))
		acc = h.Sum(nil)
	}
	return acc
}

// VerifyPassword verifies both upgraded salted hashes and legacy plaintext passwords
// (so existing production fetcher.db credentials keep working seamlessly).
func VerifyPassword(plain, stored string) (ok bool, needsUpgrade bool) {
	if strings.HasPrefix(stored, hashPrefix) {
		parts := strings.Split(stored, "$")
		if len(parts) != 4 {
			return false, false
		}
		rounds, err := strconv.Atoi(parts[1])
		if err != nil || rounds < 1000 || rounds > 500000 {
			return false, false
		}
		salt, err := hex.DecodeString(parts[2])
		if err != nil {
			return false, false
		}
		expected, err := hex.DecodeString(parts[3])
		if err != nil {
			return false, false
		}
		mac := hmac.New(sha256.New, salt)
		mac.Write([]byte(plain))
		acc := mac.Sum(nil)
		for i := 1; i < rounds; i++ {
			h := hmac.New(sha256.New, salt)
			h.Write(acc)
			h.Write([]byte(plain))
			acc = h.Sum(nil)
		}
		return subtle.ConstantTimeCompare(acc, expected) == 1, false
	}
	// Legacy plaintext compatibility
	match := subtle.ConstantTimeCompare([]byte(plain), []byte(stored)) == 1
	return match, match
}

func GenerateRandomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func GenerateTokenCode() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

func GenerateSessionID() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// SignShareLink computes an HMAC-SHA256 signature binding image, platform, and expiry unix timestamp.
// exp == 0 means permanent link (non-expiring).
func SignShareLink(secret, image, platform string, exp int64) string {
	payload := fmt.Sprintf("v1|%s|%s|%d", image, platform, exp)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// VerifyShareLink validates signature and expiration.
func VerifyShareLink(secret, image, platform, expStr, sig string) (bool, string) {
	if secret == "" || expStr == "" || sig == "" {
		return false, "缺少直链签名参数"
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp < 0 {
		return false, "直链过期时间参数无效"
	}
	if exp > 0 && time.Now().Unix() > exp {
		return false, "该免密直链已过期"
	}
	expected := SignShareLink(secret, image, platform, exp)
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(expected)) != 1 {
		return false, "直链签名校验失败"
	}
	return true, ""
}

// LoginRateLimiter mitigates brute-force attacks per client IP.
type LoginRateLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	limit    int
	window   time.Duration
}

func NewLoginRateLimiter(limit int, window time.Duration) *LoginRateLimiter {
	return &LoginRateLimiter{
		attempts: make(map[string][]time.Time),
		limit:    limit,
		window:   window,
	}
}

func (l *LoginRateLimiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-l.window)
	list := l.attempts[ip]
	kept := list[:0]
	for _, ts := range list {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, ip)
	} else {
		l.attempts[ip] = kept
	}
	return len(kept) < l.limit
}

func (l *LoginRateLimiter) RecordFailure(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if _, exists := l.attempts[ip]; !exists && len(l.attempts) >= 10000 {
		cutoff := now.Add(-l.window)
		for k, list := range l.attempts {
			kept := list[:0]
			for _, ts := range list {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(l.attempts, k)
			} else {
				l.attempts[k] = kept
			}
		}
		if len(l.attempts) >= 10000 {
			// Hard cap fallback: evict arbitrary entries to bound memory
			evicted := 0
			for k := range l.attempts {
				delete(l.attempts, k)
				evicted++
				if evicted >= 1000 {
					break
				}
			}
		}
	}
	l.attempts[ip] = append(l.attempts[ip], now)
}

func (l *LoginRateLimiter) Reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, ip)
}
