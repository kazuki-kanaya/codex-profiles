package profile

import (
	"context"

	"github.com/kazuki-kanaya/codex-profiles/internal/codex"
)

func Run(name string, args ...string) error {
	profileDir, err := ExistingProfileDir(name)
	if err != nil {
		return err
	}

	return codex.Run(context.Background(), profileDir, args...)
}
