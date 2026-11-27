package publish

import (
	"fmt"

	"shareportlite/internal/macos"
)

func platformTokens() TokenProtection {
	return EncryptedTokens(func(create bool) ([32]byte, error) {
		key, err := macos.KeychainKey(create)
		if err != nil {
			return key, fmt.Errorf("%w: %v", errTokenProtection, err)
		}
		return key, nil
	})
}
