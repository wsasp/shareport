package publish

import (
	"bytes"
	"errors"
	"testing"
)

func TestEncryptedTokensAuthenticateAndDoNotCreateOnRead(t *testing.T) {
	missing := errors.New("missing key")
	var hasKey bool
	tokens := EncryptedTokens(func(create bool) ([32]byte, error) {
		hasKey = hasKey || create
		if !hasKey {
			return [32]byte{}, missing
		}
		return [32]byte{42}, nil
	})
	token := []byte("test token")
	sealed, err := tokens.protect(token)
	if err != nil {
		t.Fatal(err)
	}
	again, err := tokens.protect(token)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(sealed, again) {
		t.Fatal("reused ciphertext")
	}
	opened, err := tokens.recover(sealed)
	if err != nil || !bytes.Equal(opened, token) {
		t.Fatalf("opened %q: %v", opened, err)
	}
	hasKey = false
	if _, err := tokens.recover(sealed); !errors.Is(err, missing) || hasKey {
		t.Fatalf("lost-key handling: %v", err)
	}
	hasKey = true
	sealed[len(sealed)-1] ^= 1
	if _, err := tokens.recover(sealed); err == nil {
		t.Fatal("modified ciphertext decrypted")
	}
}
