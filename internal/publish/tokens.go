package publish

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
)

// TokenProtection keeps the public token digest and the recoverable encrypted
// token independent. A caller can inject a key provider for an isolated profile.
type TokenProtection struct {
	protect func([]byte) ([]byte, error)
	recover func([]byte) ([]byte, error)
}

func EncryptedTokens(key func(create bool) ([32]byte, error)) TokenProtection {
	version := []byte{1}
	aead := func(create bool) (cipher.AEAD, error) {
		secret, err := key(create)
		if err != nil {
			return nil, err
		}
		defer clear(secret[:])
		block, err := aes.NewCipher(secret[:])
		if err != nil {
			return nil, err
		}
		return cipher.NewGCMWithRandomNonce(block)
	}
	return TokenProtection{
		protect: func(token []byte) ([]byte, error) {
			if len(token) == 0 {
				return nil, errInvalid
			}
			c, err := aead(true)
			if err != nil {
				return nil, err
			}
			return c.Seal(bytes.Clone(version), nil, token, version), nil
		},
		recover: func(encrypted []byte) ([]byte, error) {
			body, ok := bytes.CutPrefix(encrypted, version)
			if !ok {
				return nil, errors.New("无法识别链接的加密格式。")
			}
			c, err := aead(false)
			if err != nil {
				return nil, err
			}
			return c.Open(nil, nil, body, version)
		},
	}
}
