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
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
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

func TestEnsureVMStopsAtAHostCopyMarkItCannotClear(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "corrupt", Agent: "opencode2"}
	require.NoError(t, os.MkdirAll(state.KeyDir(key), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.KeyDir(key), "state.yaml"), []byte("{ corrupt: ["), 0o600))

	_, _, _, err := ensureVMStageWithKeepAlive(context.Background(), sessionIdentity{key: key}, image.ImageInfo{},
		preparedHome{}, &reconfigPlan{}, false, options.RunOptions{}, nil)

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
		home, &ui)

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

	err := settleHostCopy(context.Background(), nil, key, image.ImageInfo{}, home, &ui)

	require.NoError(t, err)
	assert.Equal(t, "planned-vol", home.homeVolume)
}

// prepareOverStoppedVM prepares a project whose stopped VM still exists, with
// every question confirmed.
func prepareOverStoppedVM(
	t *testing.T, recordedDigest string, breakVM func(*msbtest.MockSandboxHandle), opts options.RunOptions,
) (*msbtest.MockSandboxHandle, state.Key, *Session) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	installPrepareSandboxDockerMock(t)
	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock, connectSb := newExistingProjectVMMock(t, key, msb.SandboxStatusStopped)
	mock.CreatedSandbox = connectSb
	handle, err := mock.GetSandbox(context.Background(), vm.ProjectVMName(key))
	require.NoError(t, err)
	stopped, ok := handle.(*msbtest.MockSandboxHandle)
	require.True(t, ok)
	breakVM(stopped)
	msbtest.WithMsbMock(t, mock)
	require.NoError(t, seedHomeState(key, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: recordedDigest,
		AgentVersion: "1.0.0", AgentSource: state.AgentSourceTool,
	}))
	ui := termiotest.NewTestMock(t)
	ui.HasTerminalResult, ui.IsInteractiveResult, ui.ConfirmResult = true, true, true
	opts.Agent = "opencode2"
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	require.NoError(t, err)
	t.Cleanup(sess.Cleanup)
	return stopped, key, sess
}

func TestPrepareSandboxLeavesAResetHomeUnsettledWhenItCopiesIntoIt(t *testing.T) {
	provision := true
	_, key, sess := prepareOverStoppedVM(t, "sha256:old",
		func(h *msbtest.MockSandboxHandle) { h.ConfigErr = errors.New("unreadable config") },
		options.RunOptions{ProvisionHostConfig: &provision, HomeVolumeOnImageChange: "reset"})

	recorded, err := state.ReadState(key)
	require.NoError(t, err)
	require.NotEqual(t, "home-vol", sess.HomeVolume, "the image change did not reset the home")
	assert.Empty(t, recorded.HostCopySettledVolume)
}

func TestPrepareSandboxRecreatesAVMWhoseReplacedHomeCannotBeRead(t *testing.T) {
	provision := false
	stopped, _, sess := prepareOverStoppedVM(t, "sha256:abc123",
		func(h *msbtest.MockSandboxHandle) { h.MountsErr = errors.New("unreadable mounts") },
		options.RunOptions{ProvisionHostConfig: &provision})

	assert.True(t, stopped.DidDestroy(), "the VM with the old home was kept")
	assert.NotEqual(t, "home-vol", sess.HomeVolume)
}

func TestMarkHostCopy(t *testing.T) {
	off := false
	cases := map[string]struct {
		skipVM bool
		opts   options.RunOptions
		want   string
	}{
		"a run that copies marks the volume":  {false, options.RunOptions{}, ""},
		"a run without a VM leaves the mark":  {true, options.RunOptions{}, "home-vol"},
		"a run that copies nothing leaves it": {false, options.RunOptions{ProvisionHostConfig: &off}, "home-vol"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "marked", Agent: "opencode2"}
			require.NoError(t, seedHomeState(key,
				state.HomeState{HomeVolume: "home-vol", HostCopySettledVolume: "home-vol"}))

			require.NoError(t, markHostCopy(key, tc.skipVM, tc.opts))

			recorded, err := state.ReadState(key)
			require.NoError(t, err)
			assert.Equal(t, tc.want, recorded.HostCopySettledVolume)
		})
	}
}
