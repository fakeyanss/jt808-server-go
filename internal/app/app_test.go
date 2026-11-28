package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/fakeyanss/jt808-server-go/internal/alarmserver"
	"github.com/fakeyanss/jt808-server-go/internal/config"
	"github.com/fakeyanss/jt808-server-go/internal/media"
	"github.com/fakeyanss/jt808-server-go/internal/observability"
	"github.com/fakeyanss/jt808-server-go/internal/repository/database"
	"github.com/fakeyanss/jt808-server-go/internal/storage"
	"github.com/fakeyanss/jt808-server-go/internal/uplink"
)

// 附件角色缺少共享对象存储时必须返回稳定错误，而不是继续走到 attachmentserver.New 触发空指针。
// 这里绕过 config.ValidateServerMode（它会把该场景提前拦下），直接向守卫传 nil 依赖。
func TestCheckAttachmentBlobRejectsNil(t *testing.T) {
	err := checkAttachmentBlob(nil)
	require.ErrorIs(t, err, errAttachmentBlobRequired)
	require.Contains(t, err.Error(), "cluster.storage.backend=objectStore")
	require.Contains(t, err.Error(), "local|sharedVolume|objectStore")
}

// 有共享对象存储时守卫必须放行。
func TestCheckAttachmentBlobAcceptsBlobStore(t *testing.T) {
	blob, err := storage.NewSharedVolume(t.TempDir(), false)
	require.NoError(t, err)
	require.NoError(t, checkAttachmentBlob(blob))
}

func TestControlBaseURL(t *testing.T) {
	base, err := controlBaseURL("http://control:8081/internal/v1/uplink")
	require.NoError(t, err)
	require.Equal(t, "http://control:8081", base)

	base, err = controlBaseURL("http://control:8081/prefix/internal/v1/uplink/")
	require.NoError(t, err)
	require.Equal(t, "http://control:8081/prefix", base)

	_, err = controlBaseURL("not-a-url")
	require.Error(t, err)
}

// 指标组必须按进程真实职责选择，避免在其它角色上输出恒 0 序列。
func TestMetricGroupsByRole(t *testing.T) {
	standalone := &deps{standalone: true}
	require.Equal(t, []observability.Group{observability.GroupSessions}, standalone.metricGroups())

	gateway := &deps{hasGateway: true, uplinkSink: &uplink.HTTPSink{}}
	require.ElementsMatch(t, []observability.Group{
		observability.GroupSessions,
		observability.GroupUplinkSink,
	}, gateway.metricGroups())

	control := &deps{
		hasControl: true,
		cfg:        &config.Config{},
		storeSet:   &database.Repositories{Backend: database.BackendSQLite},
	}
	require.ElementsMatch(t, []observability.Group{
		observability.GroupMediaFiles,
		observability.GroupUplinkEvents,
		observability.GroupClockSkew,
	}, control.metricGroups())

	mediaRole := &deps{hasMedia: true, mediaServ: &media.Server{}}
	require.Equal(t, []observability.Group{observability.GroupMediaStreams}, mediaRole.metricGroups())

	attachment := &deps{
		hasAttachment: true,
		alarmServ:     &alarmserver.Server{},
		alarmOptions:  config.AlarmServerOptions{AutoUpload: true},
	}
	require.ElementsMatch(t, []observability.Group{
		observability.GroupAttachments,
		observability.GroupAttachmentTrigger,
	}, attachment.metricGroups())
}
