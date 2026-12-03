package subconscious

import (
	"errors"
	"os"
)

// Keep policy shadow accounting off until its private-file checks have a
// Windows equivalent. Unix permission bits do not describe Windows ACLs.
func openShadowFile(_ string, flags int) (*os.File, error) {
	if flags == os.O_RDONLY {
		return nil, os.ErrNotExist
	}
	return nil, errors.New("policy shadow logs are not supported on Windows")
}
