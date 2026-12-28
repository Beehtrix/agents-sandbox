package volume

import (
	"context"
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// HostCopyUI is the role set the host-copy question needs.
type HostCopyUI interface {
	OpsUI
	termio.Confirmer
	IsInteractive() bool
	DiscardTypeAhead()
}

// OfferHomeWithoutHostCopy is for a run with provision-host-config off. On a
// home volume that may hold an earlier host copy it offers a new one, as volume
// reset does, and reports whether it replaced the volume. The old volume is
// removed only on a second confirmation, and only if no project records it
// afterwards. Without an operator (which includes
// --yes), while the VM is not safely inactive, and with an unreviewed learning
// session, it only warns. A declined volume is not asked about again.
func OfferHomeWithoutHostCopy(
	ctx context.Context,
	dclient docker.Client,
	k state.Key,
	info image.ImageInfo,
	ui HostCopyUI,
) (bool, error) {
	st, err := state.ReadState(k)
	if errors.Is(err, state.ErrStateNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read state: %w", err)
	}
	old := st.HomeVolume
	if old == "" || old == st.HostCopySettledVolume {
		return false, nil
	}
	ui.Warnf("provision-host-config is off, but home volume %q may hold a copy of your host's config from "+
		"before, credentials included. Nothing is removed from it.", old)
	resetCommand := fmt.Sprintf("agents-sandbox volume reset --agent %s", k.Agent)
	if st.Learn != nil {
		ui.Warnf("It has an unreviewed learning session: review it with `agents-sandbox config learn`, "+
			"then start a new home volume with `%s`.", resetCommand)
		return false, nil
	}
	if !canReplaceHome(ctx, k, ui) {
		ui.Warnf("To start with a new home volume, stop the VM and run `%s` (--rm also removes the old one, "+
			"with its sessions, logins and changes made in the sandbox).", resetCommand)
		return false, nil
	}

	ui.Infof("A new home volume starts from the image alone, without the copied settings and logins.")
	replace, err := confirmAfterTypeAhead(ui, "Start with a new home volume?")
	if err != nil {
		return false, err
	}
	if !replace {
		ui.Infof("Keeping home volume %q. `%s` starts a new one later.", old, resetCommand)
		return false, recordHostCopyAnswer(k, old)
	}
	removeOld, err := confirmAfterTypeAhead(ui, fmt.Sprintf("Also remove the old volume %q? Its sessions, "+
		"logins and changes made in the sandbox are deleted for good.", old))
	if err != nil {
		return false, err
	}
	if err = CmdReset(ctx, dclient, k, "", info, false, false, ui); err != nil {
		return false, err
	}
	if removeOld {
		removeUnownedVolume(ctx, old, ui)
	}
	return true, nil
}

// removeUnownedVolume removes the named volume unless a project still records
// it. A failure only warns: the run already has its new home volume.
func removeUnownedVolume(ctx context.Context, name string, ui HostCopyUI) {
	ownership, err := LoadVolumeOwnership()
	if err == nil {
		err = refuseOwnedVolumes([]string{name}, ownership)
	}
	if err == nil {
		err = msb.Get().RemoveVolume(ctx, name)
	}
	if err != nil {
		ui.Warnf("keeping the old volume %q: %v", name, err)
		return
	}
	ui.Infof("removed old volume %q", name)
}

// canReplaceHome reports whether an operator can be asked and no VM may be
// using the home volume. A VM whose state cannot be read counts as using it.
func canReplaceHome(ctx context.Context, k state.Key, ui HostCopyUI) bool {
	return ui.IsInteractive() && checkForActiveVMs(ctx, msb.Get(), k) == nil
}

// ForgetHostCopyAnswer marks the project's home volume as one that may hold a
// host copy. A run that copies host config calls it before it writes.
func ForgetHostCopyAnswer(k state.Key) error {
	return recordHostCopyAnswer(k, "")
}

func recordHostCopyAnswer(k state.Key, settledVolume string) error {
	if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="writing back an unchanged mark leaves the same state on disk"
		if !exists || cur.HostCopySettledVolume == settledVolume {
			return false, nil
		}
		cur.HostCopySettledVolume = settledVolume
		return true, nil
	}); err != nil {
		return fmt.Errorf("record the host copy of the home volume: %w", err)
	}
	return nil
}

func confirmAfterTypeAhead(ui HostCopyUI, prompt string) (bool, error) {
	ui.DiscardTypeAhead()
	confirmed, err := ui.Confirm(prompt, false)
	if err != nil {
		err = fmt.Errorf("confirm the home volume change: %w", err)
	}
	return confirmed, err
}
