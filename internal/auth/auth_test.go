package auth

import (
	"errors"
	"testing"
	"time"
)

var (
	testSecret = []byte("0123456789abcdef0123456789abcdef")
	testNow    = time.Unix(1_800_000_000, 0)
	testWindow = 60 * time.Second
)

func nonceOf(b byte) [NonceSize]byte {
	var nonce [NonceSize]byte
	for i := range nonce {
		nonce[i] = b
	}
	return nonce
}

func newTestVerifier() *Verifier {
	return NewVerifier(map[string][]byte{"alice": testSecret}, testWindow)
}

func TestVerifyAcceptsValidToken(t *testing.T) {
	token := Sign("alice", testSecret, testNow, nonceOf(1))

	userID, err := newTestVerifier().Verify(token, testNow.Add(5*time.Second))
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}

	if userID != "alice" {
		t.Fatalf("Verify() user = %q, want alice", userID)
	}
}

func TestVerifyRejections(t *testing.T) {
	cases := []struct {
		name    string
		token   string
		now     time.Time
		wantErr error
	}{
		{"empty", "", testNow, ErrMalformed},
		{"no scheme", "alice.1.2.3", testNow, ErrMalformed},
		{"garbage", "Bearer not-a-token", testNow, ErrMalformed},
		{"unknown user", Sign("bob", testSecret, testNow, nonceOf(2)), testNow, ErrUnknownUser},
		{"wrong secret", Sign("alice", []byte("another-secret-another-secret!!"), testNow, nonceOf(3)), testNow, ErrBadMAC},
		{"too old", Sign("alice", testSecret, testNow, nonceOf(4)), testNow.Add(61 * time.Second), ErrExpired},
		{"from future", Sign("alice", testSecret, testNow.Add(2*time.Minute), nonceOf(5)), testNow, ErrExpired},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newTestVerifier().Verify(tc.token, tc.now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Verify() error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestVerifyRejectsTamperedUser(t *testing.T) {
	verifier := NewVerifier(map[string][]byte{"alice": testSecret, "mallory": testSecret}, testWindow)
	token := Sign("alice", testSecret, testNow, nonceOf(6))

	tampered := "Bearer mallory" + token[len("Bearer alice"):]
	if _, err := verifier.Verify(tampered, testNow); !errors.Is(err, ErrBadMAC) {
		t.Fatalf("Verify() error = %v, want ErrBadMAC", err)
	}
}

func TestVerifyRejectsReplay(t *testing.T) {
	verifier := newTestVerifier()
	token := Sign("alice", testSecret, testNow, nonceOf(7))

	if _, err := verifier.Verify(token, testNow); err != nil {
		t.Fatalf("first Verify() error = %v", err)
	}

	if _, err := verifier.Verify(token, testNow.Add(time.Second)); !errors.Is(err, ErrReplayed) {
		t.Fatalf("second Verify() error = %v, want ErrReplayed", err)
	}
}

func TestWithSecretsKeepsReplayProtection(t *testing.T) {
	verifier := newTestVerifier()
	token := Sign("alice", testSecret, testNow, nonceOf(8))

	if _, err := verifier.Verify(token, testNow); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}

	reloaded := verifier.WithSecrets(map[string][]byte{"alice": testSecret})
	if _, err := reloaded.Verify(token, testNow); !errors.Is(err, ErrReplayed) {
		t.Fatalf("Verify() after reload error = %v, want ErrReplayed", err)
	}
}

func TestNonceCacheExpiresOldEntries(t *testing.T) {
	cache := NewNonceCache(testWindow)

	for i := range 10 {
		cache.CheckAndAdd(nonceOf(byte(i)), testNow)
	}

	// 超过 2*window 后，旧条目在下一次写入时被清理。
	cache.CheckAndAdd(nonceOf(100), testNow.Add(3*testWindow))

	if got := cache.Len(); got != 1 {
		t.Fatalf("Len() = %d, want 1", got)
	}
}
