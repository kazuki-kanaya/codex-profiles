package profile

import (
	"context"
	"fmt"
	"os"

	"github.com/kazuki-kanaya/codex-profiles/internal/codex"
)

func Remove(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}

	profileDir, err := ExistingProfileDir(name)
	if err != nil {
		return err
	}
	if err := codex.Run(context.Background(), profileDir, "app-server", "daemon", "stop"); err != nil {
		return fmt.Errorf("stop daemon for profile %q before removing: %w", name, err)
	}

	return os.RemoveAll(profileDir)
}
