package observability

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/fakeyanss/jt808-server-go/internal/repository"
	"github.com/fakeyanss/jt808-server-go/internal/repository/memory"
)

func TestClockSkewSnapshot(t *testing.T) {
	metrics := NewMetrics()
	metrics.RecordClockSkew(-1500 * time.Millisecond)
	metrics.IncClockSkewAlert()

	snapshot := metrics.ClockSkewSnapshot()
	require.Equal(t, int64(-1500), snapshot.SkewMillis)
	require.Equal(t, int64(1), snapshot.Alerts)
}

func TestWritePrometheusExposesRequiredMetrics(t *testing.T) {
	var buf bytes.Buffer
	snapshot := Snapshot{
		Role:                 RoleStandalone,
		ConnectedSessions:    2,
		AckPending:           3,
		AckTimeouts:          4,
		OutboxPending:        5,
		OutboxExpired:        6,
		MediaStreams:         7,
		AttachmentsActive:    8,
		AttachmentsCompleted: 9,
		MediaFiles:           10,
		MediaFileBytes:       11,
		Uplink: UplinkSnapshot{
			Delivered: 12, Failed: 13, Timeouts: 14, Dropped: 15,
			Rejected: 16, InFlight: 17, ShardQueues: []int{7, 11},
		},
		ClusterEvents: ClusterEventSnapshot{
			DownlinkDirectoryHits: 18, DownlinkOffline: 19,
			UplinkFenced: 20, GatewayNodeFenced: 21,
		},
		GatewayNodes: GatewayNodeSnapshot{Online: 22, Offline: 23, Expired: 24},
	}
	require.NoError(t, WritePrometheus(&buf, snapshot))

	output := buf.String()
	for _, want := range []string{
		`jt808_sessions_connected{role="standalone"} 2`,
		`jt808_ack_pending{role="standalone"} 3`,
		`jt808_ack_timeouts_total{role="standalone"} 4`,
		`jt808_outbox_pending{role="standalone"} 5`,
		`jt808_outbox_expired{role="standalone"} 6`,
		`jt808_media_streams{role="standalone",scope="local"} 7`,
		`jt808_attachments_active{role="standalone",scope="local"} 8`,
		`jt808_attachments_completed_total{role="standalone",scope="local"} 9`,
		`jt808_media_files{role="standalone"} 10`,
		`jt808_media_file_bytes{role="standalone"} 11`,
		`jt808_uplink_delivered_total{role="standalone"} 12`,
		`jt808_uplink_failed_total{role="standalone"} 13`,
		`jt808_uplink_timeouts_total{role="standalone"} 14`,
		`jt808_uplink_dropped_total{role="standalone"} 15`,
		`jt808_uplink_rejected_total{role="standalone"} 16`,
		`jt808_uplink_in_flight{role="standalone"} 17`,
		`jt808_uplink_queue_depth{role="standalone",shard="0"} 7`,
		`jt808_uplink_queue_depth{role="standalone",shard="1"} 11`,
		`jt808_downlink_directory_hit_total{role="standalone"} 18`,
		`jt808_downlink_offline_total{role="standalone"} 19`,
		`jt808_uplink_fenced_total{role="standalone"} 20`,
		`jt808_gateway_node_fenced_total{role="standalone"} 21`,
		`jt808_gateway_nodes_online{role="standalone"} 22`,
		`jt808_gateway_nodes_offline{role="standalone"} 23`,
		`jt808_gateway_nodes_expired{role="standalone"} 24`,
	} {
		require.Contains(t, output, want)
	}
	require.Contains(t, output, "# TYPE jt808_ack_timeouts_total counter")
	require.Contains(t, output, "# TYPE jt808_sessions_connected gauge")
}

// 指标组过滤决定每个角色暴露哪些序列，避免恒 0 指标污染看板。
func TestWritePrometheusFiltersByRoleGroups(t *testing.T) {
	snapshot := Snapshot{
		Role:              RoleGateway,
		Groups:            []Group{GroupSessions, GroupUplinkSink},
		ConnectedSessions: 2,
	}

	var buf bytes.Buffer
	require.NoError(t, WritePrometheus(&buf, snapshot))
	output := buf.String()
	require.Contains(t, output, `jt808_sessions_connected{role="gateway"} 2`)
	require.Contains(t, output, `jt808_uplink_delivered_total{role="gateway"} 0`)
	require.NotContains(t, output, "jt808_outbox_pending")
	require.NotContains(t, output, "jt808_media_streams")

	buf.Reset()
	require.NoError(t, WritePrometheus(&buf, Snapshot{
		Role:         RoleControl,
		Groups:       []Group{GroupMediaStreams},
		MediaStreams: 4,
	}))
	require.Contains(t, buf.String(), `jt808_media_streams{role="control",scope="remote"} 4`)
	require.NotContains(t, buf.String(), "jt808_sessions_connected")
}

func TestRetentionMetricsExposed(t *testing.T) {
	metrics := NewMetrics()
	metrics.AddRetentionDeleted(RetentionCategoryLocations, 3)
	metrics.AddRetentionDeleted(RetentionCategoryMediaFiles, 2)
	metrics.IncRetentionFailure(RetentionCategoryAlarms)
	metrics.RecordRetentionRun(time.UnixMilli(1_700_000_000_000), 1500*time.Millisecond)

	snapshot := metrics.RetentionSnapshot()
	require.EqualValues(t, 3, snapshot.Deleted[RetentionCategoryLocations])
	require.EqualValues(t, 2, snapshot.Deleted[RetentionCategoryMediaFiles])
	require.EqualValues(t, 1, snapshot.Failures[RetentionCategoryAlarms])
	require.Equal(t, int64(1_700_000_000_000), snapshot.LastRunUnixMilli)
	require.Equal(t, 1500*time.Millisecond, snapshot.LastRunDuration)

	var buf bytes.Buffer
	require.NoError(t, WritePrometheus(&buf, Snapshot{
		Role:      RoleControl,
		Groups:    []Group{GroupRetention},
		Retention: snapshot,
	}))
	output := buf.String()
	for _, want := range []string{
		`jt808_retention_deleted_total{role="control",category="locations"} 3`,
		`jt808_retention_deleted_total{role="control",category="mediaFiles"} 2`,
		`jt808_retention_deleted_total{role="control",category="alarms"} 0`,
		`jt808_retention_failures_total{role="control",category="alarms"} 1`,
		`jt808_retention_last_run_timestamp_seconds{role="control"} 1700000000`,
		`jt808_retention_last_run_duration_seconds{role="control"} 1.5`,
	} {
		require.Contains(t, output, want)
	}
}

func TestOrphanMetricsExposed(t *testing.T) {
	metrics := NewMetrics()
	metrics.AddOrphanScan(10, 3, 7, 1)
	metrics.RecordOrphanScan(time.UnixMilli(1_700_000_000_000), 250*time.Millisecond)

	snapshot := metrics.OrphanSnapshot()
	require.EqualValues(t, 10, snapshot.Scanned)
	require.EqualValues(t, 3, snapshot.Deleted)
	require.EqualValues(t, 7, snapshot.Skipped)
	require.EqualValues(t, 1, snapshot.Failures)
	require.Equal(t, int64(1_700_000_000_000), snapshot.LastRunUnixMilli)
	require.Equal(t, 250*time.Millisecond, snapshot.LastRunDuration)

	var buf bytes.Buffer
	require.NoError(t, WritePrometheus(&buf, Snapshot{
		Role:   RoleControl,
		Groups: []Group{GroupOrphan},
		Orphan: snapshot,
	}))
	output := buf.String()
	for _, want := range []string{
		`jt808_orphan_files_scanned_total{role="control"} 10`,
		`jt808_orphan_files_deleted_total{role="control"} 3`,
		`jt808_orphan_files_skipped_total{role="control"} 7`,
		`jt808_orphan_scan_failures_total{role="control"} 1`,
		`jt808_orphan_scan_last_run_timestamp_seconds{role="control"} 1700000000`,
		`jt808_orphan_scan_last_run_duration_seconds{role="control"} 0.25`,
	} {
		require.Contains(t, output, want)
	}
}

func TestProviderReadyReportsEachCheck(t *testing.T) {
	failing := errors.New("database unavailable")
	provider := &Provider{Checks: []Check{
		{Name: "database", Fn: func(context.Context) error { return failing }},
		{Name: "outbox", Fn: func(context.Context) error { return nil }},
	}}

	results := provider.Ready(context.Background())
	require.Len(t, results, 2)
	require.Equal(t, "database", results[0].Name)
	require.ErrorIs(t, results[0].Err, failing)
	require.Equal(t, "outbox", results[1].Name)
	require.True(t, results[1].OK())
}

// 降级检查不算失败：OK 仍为 true，但必须能被调用方识别为 degraded。
func TestProviderReadyReportsDegraded(t *testing.T) {
	provider := &Provider{Checks: []Check{
		{Name: "embedded_database", Fn: func(context.Context) error {
			return Degraded("cluster is running on embedded sqlite")
		}},
	}}

	results := provider.Ready(context.Background())
	require.Len(t, results, 1)
	require.True(t, results[0].OK())
	require.True(t, results[0].IsDegraded())
	require.ErrorContains(t, results[0].Err, "embedded sqlite")
}

func TestProviderSnapshotAddsCounters(t *testing.T) {
	metrics := NewMetrics()
	metrics.IncAckTimeout()
	metrics.IncAckTimeout()
	provider := &Provider{
		Metrics: metrics,
		Collect: func(context.Context) Snapshot { return Snapshot{MediaStreams: 1} },
	}

	snapshot := provider.Snapshot(context.Background())
	require.Equal(t, 1, snapshot.MediaStreams)
	require.Equal(t, int64(2), snapshot.AckTimeouts)
}

func TestCheckOutboxBacklog(t *testing.T) {
	now := time.Now()
	repo := memory.NewCommandRepository()
	commands := []*repository.DownlinkCommand{
		{CommandID: "expired-1", IdempotencyKey: "idem-1", Phone: "1001", MsgID: 0x8105, Serial: 1, Status: repository.CommandStatusPending, ExpiresAt: now.Add(-time.Minute)},
		{CommandID: "expired-2", IdempotencyKey: "idem-2", Phone: "1002", MsgID: 0x8105, Serial: 2, Status: repository.CommandStatusPending, ExpiresAt: now.Add(-time.Second)},
		{CommandID: "live", IdempotencyKey: "idem-3", Phone: "1003", MsgID: 0x8105, Serial: 3, Status: repository.CommandStatusPending, ExpiresAt: now.Add(time.Minute)},
	}
	for _, command := range commands {
		_, _, err := repo.Enqueue(context.Background(), command)
		require.NoError(t, err)
	}

	require.Error(t, CheckOutboxBacklog(context.Background(), repo, now, 2))
	require.NoError(t, CheckOutboxBacklog(context.Background(), repo, now, 3))

	pending, expired, err := OutboxStats(context.Background(), repo, now)
	require.NoError(t, err)
	require.Equal(t, 3, pending)
	require.Equal(t, 2, expired)
	require.NoError(t, CheckOutboxBacklog(context.Background(), nil, now, 1))
}

func TestCheckWritableDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, CheckWritableDir(dir))

	missing := filepath.Join(dir, "missing")
	require.Error(t, CheckWritableDir(missing))

	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	require.Error(t, CheckWritableDir(file))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		require.False(t, strings.HasPrefix(entry.Name(), ".jt808-ready-"), "probe file must be removed")
	}
}
