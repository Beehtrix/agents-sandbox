package prepare

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// prepareWithoutHostCopy prepares a project whose recorded home volume may hold
// a host copy, with the copy switched off and every question confirmed.
func prepareWithoutHostCopy(
	t *testing.T, onRemove func(state.Key), confirmErr error,
) (*Session, state.Key, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	mock := installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	mock.RemoveVolumeFn = func(context.Context, string) error {
		onRemove(key)
		return nil
	}
	provision := false
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true
	ui.ConfirmErr = confirmErr
	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}),
		false, &ui)
	return sess, key, err
}

func TestPrepareSandboxMountsTheNewHomeVolumeOfAConfirmedSwitchOff(t *testing.T) {
	sess, key, err := prepareWithoutHostCopy(t, func(state.Key) {}, nil)

	require.NoError(t, err)
	defer sess.Cleanup()
	recorded, err := state.ReadState(key)
	require.NoError(t, err)
	assert.NotEqual(t, "home-vol", sess.HomeVolume)
	assert.Equal(t, recorded.HomeVolume, sess.HomeVolume)
}

func TestPrepareSandboxReportsAnUnreadableStateAfterTheReplacement(t *testing.T) {
	_, _, err := prepareWithoutHostCopy(t, func(key state.Key) {
		require.NoError(t, os.WriteFile(filepath.Join(state.KeyDir(key), "state.yaml"), []byte("{ corrupt: ["), 0o600))
	}, nil)

	require.ErrorContains(t, err, "read the new home volume")
	require.ErrorIs(t, err, state.ErrStateUnparsable)
}

func TestPrepareSandboxStopsWhenTheHomeVolumeQuestionFails(t *testing.T) {
	_, _, err := prepareWithoutHostCopy(t, func(state.Key) {}, errors.New("eof"))

	require.ErrorContains(t, err, "eof")
}

func TestSettleHostCopyReportsAMarkItCannotClear(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "corrupt", Agent: "opencode2"}
	require.NoError(t, os.MkdirAll(state.KeyDir(key), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.KeyDir(key), "state.yaml"), []byte("{ corrupt: ["), 0o600))
	ui := termiotest.NewTestMock(t)

	err := settleHostCopy(context.Background(), nil, key, image.ImageInfo{}, &preparedHome{}, true, &ui)

	require.ErrorContains(t, err, "host copy")
}

func TestSettleHostCopyHandsOverTheNewHomeState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true
	home := &preparedHome{homeVolume: "home-vol"}

	err := settleHostCopy(context.Background(), docker.Get(), key, image.ImageInfo{Digest: "sha256:abc123"},
		home, false, &ui)

	require.NoError(t, err)
	assert.NotEqual(t, "home-vol", home.homeVolume)
	assert.Equal(t, home.homeVolume, home.homeState.HomeVolume)
}

func TestPrepareSandboxAsksNothingWithoutAVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	provision := false
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true

	sess, err := PrepareSandbox(context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provision}), true, &ui)

	require.NoError(t, err)
	defer sess.Cleanup()
	assert.Empty(t, ui.ConfirmCalls)
	assert.Equal(t, "home-vol", sess.HomeVolume)
}

func TestSettleHostCopyKeepsTheHomeItDidNotReplace(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxMSBMock(t)
	key := state.Key{Slug: "declined", Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult = true, true
	home := &preparedHome{homeVolume: "planned-vol"}

	err := settleHostCopy(context.Background(), nil, key, image.ImageInfo{}, home, false, &ui)

	require.NoError(t, err)
	assert.Equal(t, "planned-vol", home.homeVolume)
}
