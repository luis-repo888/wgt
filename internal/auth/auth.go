// Package auth 生成和校验 WebSocket 握手中的认证 token，
// 在流量进入 WireGuard 之前挡掉主动探测和重放。
//
// token 格式：Bearer <user_id>.<unix秒>.<nonce>.<mac>，nonce 和 mac 为无填充 base64url；
// mac = HMAC-SHA256(secret, macLabel | user_id | unix秒 | nonce)。
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// TokenHeader 用标准的 Authorization 头，避免自定义头成为特征。
	TokenHeader = "Authorization"

	// NonceSize 是每个 token 随机数的字节数。
	NonceSize = 16

	tokenScheme = "Bearer "
	tokenFields = 4

	// macLabel 做域分隔，防止同一密钥被挪用到别的 HMAC 场景。
	macLabel = "wgt-auth-v1"
)

var (
	ErrMalformed   = errors.New("malformed token")
	ErrUnknownUser = errors.New("unknown user")
	ErrExpired     = errors.New("token outside time window")
	ErrBadMAC      = errors.New("token mac mismatch")
	ErrReplayed    = errors.New("token replayed")
)

var encoding = base64.RawURLEncoding

// Token 是解析后的认证 token；MAC 覆盖 UserID、Timestamp 和 Nonce。
type Token struct {
	UserID    string
	Timestamp time.Time
	Nonce     [NonceSize]byte
	MAC       []byte
}

// Sign 生成 Authorization 头的值。nonce 由调用方传入，便于测试固定输出。
func Sign(userID string, secret []byte, now time.Time, nonce [NonceSize]byte) string {
	unixSeconds := now.Unix()
	mac := computeMAC(secret, userID, unixSeconds, nonce)

	fields := []string{
		userID,
		strconv.FormatInt(unixSeconds, 10),
		encoding.EncodeToString(nonce[:]),
		encoding.EncodeToString(mac),
	}

	return tokenScheme + strings.Join(fields, ".")
}

// Parse 解析 Authorization 头的值，只检查格式，不校验 MAC。
func Parse(headerValue string) (Token, error) {
	var token Token

	body, hasScheme := strings.CutPrefix(headerValue, tokenScheme)
	if !hasScheme {
		return token, ErrMalformed
	}

	fields := strings.Split(body, ".")
	if len(fields) != tokenFields || fields[0] == "" {
		return token, ErrMalformed
	}

	unixSeconds, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return token, ErrMalformed
	}

	nonce, err := encoding.DecodeString(fields[2])
	if err != nil || len(nonce) != NonceSize {
		return token, ErrMalformed
	}

	mac, err := encoding.DecodeString(fields[3])
	if err != nil || len(mac) != sha256.Size {
		return token, ErrMalformed
	}

	token.UserID = fields[0]
	token.Timestamp = time.Unix(unixSeconds, 0)
	copy(token.Nonce[:], nonce)
	token.MAC = mac

	return token, nil
}

// Verifier 在服务端校验 token：格式、用户存在、时间窗口、MAC、防重放，依次检查。
// 防重放放在 MAC 之后，避免伪造的 token 占满 nonce 缓存。
type Verifier struct {
	secrets map[string][]byte
	window  time.Duration
	nonces  *NonceCache
}

// NewVerifier 用用户密钥表和时间窗口创建校验器。
func NewVerifier(secrets map[string][]byte, window time.Duration) *Verifier {
	return &Verifier{
		secrets: secrets,
		window:  window,
		nonces:  NewNonceCache(window),
	}
}

// WithSecrets 返回使用新用户表的校验器，沿用原来的 nonce 缓存，重载配置后防重放不会出现空窗。
func (v *Verifier) WithSecrets(secrets map[string][]byte) *Verifier {
	return &Verifier{
		secrets: secrets,
		window:  v.window,
		nonces:  v.nonces,
	}
}

// Verify 校验 Authorization 头的值，成功时返回用户 ID。
func (v *Verifier) Verify(headerValue string, now time.Time) (string, error) {
	token, err := Parse(headerValue)
	if err != nil {
		return "", err
	}

	secret, ok := v.secrets[token.UserID]
	if !ok {
		return "", ErrUnknownUser
	}

	skew := now.Sub(token.Timestamp).Abs()
	if skew > v.window {
		return "", ErrExpired
	}

	expectedMAC := computeMAC(secret, token.UserID, token.Timestamp.Unix(), token.Nonce)
	if !hmac.Equal(expectedMAC, token.MAC) {
		return "", ErrBadMAC
	}

	if !v.nonces.CheckAndAdd(token.Nonce, now) {
		return "", ErrReplayed
	}

	return token.UserID, nil
}

func computeMAC(secret []byte, userID string, unixSeconds int64, nonce [NonceSize]byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(macLabel))
	mac.Write([]byte{0})
	mac.Write([]byte(userID))
	mac.Write([]byte{0})
	mac.Write([]byte(strconv.FormatInt(unixSeconds, 10)))
	mac.Write([]byte{0})
	mac.Write(nonce[:])
	return mac.Sum(nil)
}

// NonceCache 记录近期见过的 nonce。token 的时间戳可以比当前时间早或晚 window，
// 所以一个 nonce 最多在 2*window 内有效，超过后即可清理，内存占用有上限。
type NonceCache struct {
	mu        sync.Mutex
	retention time.Duration
	lastSweep time.Time
	seenAt    map[[NonceSize]byte]time.Time
}

// NewNonceCache 创建一个按 2*window 过期的 nonce 缓存。
func NewNonceCache(window time.Duration) *NonceCache {
	return &NonceCache{
		retention: 2 * window,
		seenAt:    make(map[[NonceSize]byte]time.Time),
	}
}

// CheckAndAdd 在 nonce 首次出现时记录并返回 true，重复出现返回 false。
func (c *NonceCache) CheckAndAdd(nonce [NonceSize]byte, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sweepLocked(now)

	if _, seen := c.seenAt[nonce]; seen {
		return false
	}

	c.seenAt[nonce] = now
	return true
}

// sweepLocked 每过 retention/2 清理一次过期条目，把清理成本摊到多次调用上。
func (c *NonceCache) sweepLocked(now time.Time) {
	if now.Sub(c.lastSweep) < c.retention/2 {
		return
	}
	c.lastSweep = now

	for nonce, seenAt := range c.seenAt {
		if now.Sub(seenAt) > c.retention {
			delete(c.seenAt, nonce)
		}
	}
}

// Len 返回缓存中的 nonce 数量，用于测试和监控。
func (c *NonceCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.seenAt)
}
