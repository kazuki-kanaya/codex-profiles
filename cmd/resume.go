package cmd

import (
	"context"

	"github.com/kazuki-kanaya/codex-profiles/internal/codex"
	"github.com/kazuki-kanaya/codex-profiles/internal/profile"
)

// resumeSession opens the native Codex session picker of profile name over
// sessions of every account.
func resumeSession(name string) error {
	profileDir, err := profile.ExistingProfileDir(name)
	if err != nil {
		return err
	}
	return codex.Resume(context.Background(), profileDir)
}
