// Package observability 提供进程级运行指标与就绪检查。
//
// 设计边界：
//   - 只做读侧观测与判定，不改变业务路径；
//   - 指标以 Prometheus 文本格式手工输出，不引入额外依赖；
//   - 计数型指标由本包持有，容量型指标由调用方在采集时从各组件读取。
package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fakeyanss/jt808-server-go/internal/repository"
)

// Role 是进程承担的运行角色：写入指标时作为 role 标签，并用于选择指标组。
type Role string

const (
	RoleUnknown    Role = "unknown"
	RoleStandalone Role = "standalone"
	RoleGateway    Role = "gateway"
	RoleControl    Role = "control"
	RoleMedia      Role = "media"
	RoleAttachment Role = "attachment"
	// RoleMixed 表示单进程承担多个集群角色（standalone 之外的组合部署）。
	RoleMixed Role = "mixed"
)

// Group 是可独立开关的指标组。
// 只登记进程真实承担职责的组，避免在其它角色上输出恒为 0 的序列。
type Group string

const (
	GroupSessions          Group = "sessions"
	GroupUplinkSink        Group = "uplink_sink"
	GroupOutbox            Group = "outbox"
	GroupTerminalReply     Group = "terminal_reply"
	GroupGatewayNodes      Group = "gateway_nodes"
	GroupDownlinkDirectory Group = "downlink_directory"
	GroupFencing           Group = "fencing"
	GroupClockSkew         Group = "clock_skew"
	GroupMediaFiles        Group = "media_files"
	GroupMediaAllocations  Group = "media_allocations"
	GroupFTP1078           Group = "ftp1078"
	GroupRetention         Group = "retention"
	GroupOrphan            Group = "orphan"
	GroupMediaStreams      Group = "media_streams"
	GroupAttachments       Group = "attachments"
	GroupAttachmentTrigger Group = "attachment_trigger"
	GroupUplinkEvents      Group = "uplink_events"
	GroupMediaNodes        Group = "media_nodes"
)

// DefaultExpiredOutboxThreshold 是就绪检查允许的过期 pending 命令上限。
// 超过该值说明重投调度没有正常工作，继续接收新命令只会扩大堆积。
const DefaultExpiredOutboxThreshold = 100

// 保留期清理的指标类别，与清理任务的分表策略一一对应。
const (
	RetentionCategoryLocations          = "locations"
	RetentionCategoryAlarms             = "alarms"
	RetentionCategoryMediaFiles         = "mediaFiles"
	RetentionCategoryMediaCaptures      = "mediaCaptures"
	RetentionCategoryMediaSearchResults = "mediaSearchResults"
	RetentionCategoryRecordingSegments  = "recordingSegments"
)

// retentionCounter 是单个类别的累计删除与失败计数。
type retentionCounter struct {
	deleted  atomic.Int64
	failures atomic.Int64
}

// Metrics 持有进程内累计计数器。
// 只在明确的终态事件上自增，避免把中间重试也计入。
type Metrics struct {
	ackTimeouts atomic.Int64
	retentionMu sync.Mutex
	retention   map[string]*retentionCounter
	// retentionLastRun 与 retentionLastDuration 记录最近一次清理任务的时间与耗时。
	retentionLastRun      atomic.Int64
	retentionLastDuration atomic.Int64
	// 孤儿文件扫描的累计计数与最近一次运行信息。
	orphanScanned      atomic.Int64
	orphanDeleted      atomic.Int64
	orphanSkipped      atomic.Int64
	orphanFailures     atomic.Int64
	orphanLastRun      atomic.Int64
	orphanLastDuration atomic.Int64
	// 终端应答处理结果，按 outcome 分别计数。
	terminalReplyAcked          atomic.Int64
	terminalReplyFailed         atomic.Int64
	terminalReplyRetryScheduled atomic.Int64
	terminalReplyDuplicate      atomic.Int64
	terminalReplyLate           atomic.Int64
	terminalReplyUnmatched      atomic.Int64
	terminalReplyIgnored        atomic.Int64
	// 上行事件在控制面的终态计数：409 丢弃、超限丢弃、非图片 0x0801、提交标记失败。
	uplinkOversized     atomic.Int64
	mediaTypeRejected   atomic.Int64
	storageCommitFailed atomic.Int64
	// 0x9208 自动触发因角色拆分未装配的次数；>0 表示附件上行需要人工触发。
	autoUploadSkipped atomic.Int64
	// 目录路由与围栏事件：命中、离线、上行 generation 围栏、节点实例围栏。
	downlinkDirectoryHits atomic.Int64
	downlinkOffline       atomic.Int64
	uplinkFenced          atomic.Int64
	gatewayNodeFenced     atomic.Int64
	// 时钟偏差探针：最近一次与数据库时间的偏差（毫秒）与超阈值告警次数。
	clockSkewMillis atomic.Int64
	clockSkewAlerts atomic.Int64
	// 1078 FTP：完成清单与切片不一致的异常次数、0x9207 推送失败次数。
	ftp1078DoneAnomaly   atomic.Int64
	ftpControlPushFailed atomic.Int64
	// 媒体端点分配：没有可用节点、分配尝试全部失败。
	mediaAllocationsNoNode atomic.Int64
	mediaAllocationsFailed atomic.Int64
}

// NewMetrics 创建进程级计数器。
func NewMetrics() *Metrics { return &Metrics{} }

// IncAckTimeout 记录一次应答超时（重传耗尽）。
func (m *Metrics) IncAckTimeout() {
	if m == nil {
		return
	}
	m.ackTimeouts.Add(1)
}

// AckTimeouts 返回累计应答超时次数。
func (m *Metrics) AckTimeouts() int64 {
	if m == nil {
		return 0
	}
	return m.ackTimeouts.Load()
}

// TerminalReplySnapshot 是终端应答处理结果的累计计数。
type TerminalReplySnapshot struct {
	Acked          int64
	Failed         int64
	RetryScheduled int64
	Duplicate      int64
	Late           int64
	Unmatched      int64
	Ignored        int64
}

// IncTerminalReply 记录一次终端应答处理结果。
// 只有真正推进状态或明确分类的终态才计数，仓储错误不计入。
func (m *Metrics) IncTerminalReply(outcome string) {
	if m == nil {
		return
	}
	switch outcome {
	case "acked":
		m.terminalReplyAcked.Add(1)
	case "failed":
		m.terminalReplyFailed.Add(1)
	case "retry_scheduled":
		m.terminalReplyRetryScheduled.Add(1)
	case "duplicate":
		m.terminalReplyDuplicate.Add(1)
	case "late":
		m.terminalReplyLate.Add(1)
	case "unmatched":
		m.terminalReplyUnmatched.Add(1)
	case "ignored":
		m.terminalReplyIgnored.Add(1)
	}
}

// TerminalReplySnapshot 返回终端应答指标副本。
func (m *Metrics) TerminalReplySnapshot() TerminalReplySnapshot {
	if m == nil {
		return TerminalReplySnapshot{}
	}
	return TerminalReplySnapshot{
		Acked:          m.terminalReplyAcked.Load(),
		Failed:         m.terminalReplyFailed.Load(),
		RetryScheduled: m.terminalReplyRetryScheduled.Load(),
		Duplicate:      m.terminalReplyDuplicate.Load(),
		Late:           m.terminalReplyLate.Load(),
		Unmatched:      m.terminalReplyUnmatched.Load(),
		Ignored:        m.terminalReplyIgnored.Load(),
	}
}

// UplinkEventSnapshot 是上行事件在控制面的终态计数。
type UplinkEventSnapshot struct {
	Oversized           int64
	MediaTypeRejected   int64
	StorageCommitFailed int64
}

// IncUplinkOversized 记录一次超过 maxBodyBytes 的消息体丢弃（仍会应答）。
func (m *Metrics) IncUplinkOversized() {
	if m == nil {
		return
	}
	m.uplinkOversized.Add(1)
}

// IncMediaTypeRejected 记录一次 0x0801 携带非图片类型的拒收（仍会应答）。
func (m *Metrics) IncMediaTypeRejected() {
	if m == nil {
		return
	}
	m.mediaTypeRejected.Add(1)
}

// IncStorageCommitFailed 记录一次文件已落库但提交标记失败的告警。
func (m *Metrics) IncStorageCommitFailed() {
	if m == nil {
		return
	}
	m.storageCommitFailed.Add(1)
}

// IncFTP1078DoneAnomaly 记录一次 .done 清单存在但切片不连续/缺片的异常。
func (m *Metrics) IncFTP1078DoneAnomaly() {
	if m == nil {
		return
	}
	m.ftp1078DoneAnomaly.Add(1)
}

// FTP1078DoneAnomaly 返回完成清单异常累计次数。
func (m *Metrics) FTP1078DoneAnomaly() int64 {
	if m == nil {
		return 0
	}
	return m.ftp1078DoneAnomaly.Load()
}

// IncFTPControlPushFailed 记录一次 0x9207 推送到附件节点失败。
func (m *Metrics) IncFTPControlPushFailed() {
	if m == nil {
		return
	}
	m.ftpControlPushFailed.Add(1)
}

// FTPControlPushFailed 返回 0x9207 推送失败累计次数。
func (m *Metrics) FTPControlPushFailed() int64 {
	if m == nil {
		return 0
	}
	return m.ftpControlPushFailed.Load()
}

// IncMediaAllocationNoNode 记录一次因没有可用媒体节点而拒绝的端点申请。
func (m *Metrics) IncMediaAllocationNoNode() {
	if m == nil {
		return
	}
	m.mediaAllocationsNoNode.Add(1)
}

// IncMediaAllocationFailed 记录一次所有候选节点都创建失败的端点申请。
func (m *Metrics) IncMediaAllocationFailed() {
	if m == nil {
		return
	}
	m.mediaAllocationsFailed.Add(1)
}

// MediaAllocationSnapshot 是媒体端点分配的累计结果。
type MediaAllocationSnapshot struct {
	NoNode int64
	Failed int64
}

// MediaAllocationSnapshot 返回媒体端点分配计数副本。
func (m *Metrics) MediaAllocationSnapshot() MediaAllocationSnapshot {
	if m == nil {
		return MediaAllocationSnapshot{}
	}
	return MediaAllocationSnapshot{
		NoNode: m.mediaAllocationsNoNode.Load(),
		Failed: m.mediaAllocationsFailed.Load(),
	}
}

// IncAutoUploadSkipped 记录一次 0x9208 自动触发因角色拆分而不可用的告警。
func (m *Metrics) IncAutoUploadSkipped() {
	if m == nil {
		return
	}
	m.autoUploadSkipped.Add(1)
}

// AutoUploadSkipped 返回 0x9208 自动触发被跳过的累计次数。
func (m *Metrics) AutoUploadSkipped() int64 {
	if m == nil {
		return 0
	}
	return m.autoUploadSkipped.Load()
}

// ClusterEventSnapshot 是集群路由与围栏的累计事件。
type ClusterEventSnapshot struct {
	// DownlinkDirectoryHits 是 directory 模式成功定位到可用节点的次数。
	DownlinkDirectoryHits int64
	// DownlinkOffline 是 directory 模式查不到可用归属、直接返回 offline 的次数。
	DownlinkOffline int64
	// UplinkFenced 是上行事件 generation 落后于目录被丢弃的次数。
	UplinkFenced int64
	// GatewayNodeFenced 是节点心跳因 instance 过期被拒绝的次数。
	GatewayNodeFenced int64
}

// IncDownlinkDirectoryHit 记录一次目录路由命中。
func (m *Metrics) IncDownlinkDirectoryHit() {
	if m == nil {
		return
	}
	m.downlinkDirectoryHits.Add(1)
}

// IncDownlinkOffline 记录一次目录路由判定 offline。
func (m *Metrics) IncDownlinkOffline() {
	if m == nil {
		return
	}
	m.downlinkOffline.Add(1)
}

// IncUplinkFenced 记录一次上行事件被 generation 围栏丢弃。
func (m *Metrics) IncUplinkFenced() {
	if m == nil {
		return
	}
	m.uplinkFenced.Add(1)
}

// IncGatewayNodeFenced 记录一次节点实例被新注册顶替后的心跳拒绝。
func (m *Metrics) IncGatewayNodeFenced() {
	if m == nil {
		return
	}
	m.gatewayNodeFenced.Add(1)
}

// ClusterEventSnapshot 返回集群路由与围栏事件计数副本。
func (m *Metrics) ClusterEventSnapshot() ClusterEventSnapshot {
	if m == nil {
		return ClusterEventSnapshot{}
	}
	return ClusterEventSnapshot{
		DownlinkDirectoryHits: m.downlinkDirectoryHits.Load(),
		DownlinkOffline:       m.downlinkOffline.Load(),
		UplinkFenced:          m.uplinkFenced.Load(),
		GatewayNodeFenced:     m.gatewayNodeFenced.Load(),
	}
}

// ClockSkewSnapshot 是时钟偏差探针的观测结果。
type ClockSkewSnapshot struct {
	// SkewMillis 是最近一次数据库时间减进程时间的偏差；正数表示进程时钟偏慢。
	SkewMillis int64
	// Alerts 是累计偏差超阈值次数。
	Alerts int64
}

// RecordClockSkew 记录一次时钟偏差观测，只用于展示与告警，不参与判定。
func (m *Metrics) RecordClockSkew(skew time.Duration) {
	if m == nil {
		return
	}
	m.clockSkewMillis.Store(skew.Milliseconds())
}

// IncClockSkewAlert 记录一次偏差超阈值告警。
func (m *Metrics) IncClockSkewAlert() {
	if m == nil {
		return
	}
	m.clockSkewAlerts.Add(1)
}

// ClockSkewSnapshot 返回时钟偏差探针的观测结果。
func (m *Metrics) ClockSkewSnapshot() ClockSkewSnapshot {
	if m == nil {
		return ClockSkewSnapshot{}
	}
	return ClockSkewSnapshot{
		SkewMillis: m.clockSkewMillis.Load(),
		Alerts:     m.clockSkewAlerts.Load(),
	}
}

// UplinkEventSnapshot 返回上行事件终态计数副本。
func (m *Metrics) UplinkEventSnapshot() UplinkEventSnapshot {
	if m == nil {
		return UplinkEventSnapshot{}
	}
	return UplinkEventSnapshot{
		Oversized:           m.uplinkOversized.Load(),
		MediaTypeRejected:   m.mediaTypeRejected.Load(),
		StorageCommitFailed: m.storageCommitFailed.Load(),
	}
}

// retentionCounterFor 返回类别对应的计数器，调用方需持有 retentionMu。
func (m *Metrics) retentionCounterFor(category string) *retentionCounter {
	if m.retention == nil {
		m.retention = make(map[string]*retentionCounter)
	}
	counter := m.retention[category]
	if counter == nil {
		counter = &retentionCounter{}
		m.retention[category] = counter
	}
	return counter
}

// AddRetentionDeleted 累加某类别本次清理删除的行数。
func (m *Metrics) AddRetentionDeleted(category string, rows int64) {
	if m == nil || rows <= 0 {
		return
	}
	m.retentionMu.Lock()
	counter := m.retentionCounterFor(category)
	m.retentionMu.Unlock()
	counter.deleted.Add(rows)
}

// IncRetentionFailure 累加某类别本次清理的失败次数。
func (m *Metrics) IncRetentionFailure(category string) {
	if m == nil {
		return
	}
	m.retentionMu.Lock()
	counter := m.retentionCounterFor(category)
	m.retentionMu.Unlock()
	counter.failures.Add(1)
}

// RecordRetentionRun 记录一次清理任务的完成时间与总耗时。
func (m *Metrics) RecordRetentionRun(at time.Time, duration time.Duration) {
	if m == nil {
		return
	}
	m.retentionLastRun.Store(at.UnixMilli())
	m.retentionLastDuration.Store(duration.Milliseconds())
}

// AddOrphanScan 累加一次孤儿文件扫描的统计量。
func (m *Metrics) AddOrphanScan(scanned, deleted, skipped, failures int64) {
	if m == nil {
		return
	}
	m.orphanScanned.Add(scanned)
	m.orphanDeleted.Add(deleted)
	m.orphanSkipped.Add(skipped)
	m.orphanFailures.Add(failures)
}

// RecordOrphanScan 记录一次孤儿文件扫描的完成时间与总耗时。
func (m *Metrics) RecordOrphanScan(at time.Time, duration time.Duration) {
	if m == nil {
		return
	}
	m.orphanLastRun.Store(at.UnixMilli())
	m.orphanLastDuration.Store(duration.Milliseconds())
}

// OrphanSnapshot 是孤儿文件扫描的累计指标副本。
type OrphanSnapshot struct {
	Scanned          int64
	Deleted          int64
	Skipped          int64
	Failures         int64
	LastRunUnixMilli int64
	LastRunDuration  time.Duration
}

// OrphanSnapshot 返回孤儿文件扫描指标的副本；未执行过时各计数为 0。
func (m *Metrics) OrphanSnapshot() OrphanSnapshot {
	if m == nil {
		return OrphanSnapshot{}
	}
	return OrphanSnapshot{
		Scanned:          m.orphanScanned.Load(),
		Deleted:          m.orphanDeleted.Load(),
		Skipped:          m.orphanSkipped.Load(),
		Failures:         m.orphanFailures.Load(),
		LastRunUnixMilli: m.orphanLastRun.Load(),
		LastRunDuration:  time.Duration(m.orphanLastDuration.Load()) * time.Millisecond,
	}
}

// RetentionSnapshot 是清理任务累计指标的副本。
type RetentionSnapshot struct {
	Deleted  map[string]int64
	Failures map[string]int64
	// LastRunUnixMilli 为 0 表示尚未执行过清理。
	LastRunUnixMilli int64
	LastRunDuration  time.Duration
}

// RetentionSnapshot 返回清理任务指标的副本；未执行过时各计数为 0。
func (m *Metrics) RetentionSnapshot() RetentionSnapshot {
	snapshot := RetentionSnapshot{
		Deleted:  make(map[string]int64),
		Failures: make(map[string]int64),
	}
	if m == nil {
		return snapshot
	}
	m.retentionMu.Lock()
	for category, counter := range m.retention {
		snapshot.Deleted[category] = counter.deleted.Load()
		snapshot.Failures[category] = counter.failures.Load()
	}
	m.retentionMu.Unlock()
	snapshot.LastRunUnixMilli = m.retentionLastRun.Load()
	snapshot.LastRunDuration = time.Duration(m.retentionLastDuration.Load()) * time.Millisecond
	return snapshot
}

// Snapshot 是一次指标采集的结果。
type Snapshot struct {
	// Role 与 Groups 决定 exposition 中的 role 标签与输出的指标组。
	Role   Role
	Groups []Group

	ConnectedSessions    int
	AckPending           int
	OutboxPending        int
	OutboxExpired        int
	MediaStreams         int
	AttachmentsActive    int64
	AttachmentsCompleted int64
	// MediaFiles 与 MediaFileBytes 是 0x0801 落盘文件的存量，
	// 用于发现媒体目录在生产环境无声膨胀。
	MediaFiles     int64
	MediaFileBytes int64
	AckTimeouts    int64
	// Retention 是历史数据清理任务的累计指标。
	Retention RetentionSnapshot
	// Orphan 是媒体目录孤儿文件扫描的累计指标。
	Orphan OrphanSnapshot
	// Uplink 是上行出口的累计投递指标；未启用外部出口时全为 0。
	Uplink UplinkSnapshot
	// TerminalReply 是终端应答处理结果的累计指标。
	TerminalReply TerminalReplySnapshot
	// UplinkEvent 是上行事件在控制面被丢弃/拒收的累计指标。
	UplinkEvent UplinkEventSnapshot
	// AutoUploadSkipped 是 0x9208 自动触发因角色拆分被跳过的累计次数。
	AutoUploadSkipped int64
	// ClusterEvents 是目录路由与围栏的累计事件。
	ClusterEvents ClusterEventSnapshot
	// GatewayNodes 是节点存活水位；由采集时查询共享库得到。
	GatewayNodes GatewayNodeSnapshot
	// ClockSkew 是进程时钟与数据库时间的偏差观测。
	ClockSkew ClockSkewSnapshot
	// FTP1078 是 1078 FTP 链路的异常与推送失败计数。
	FTP1078 FTP1078Snapshot
	// MediaAllocations 是媒体端点分配的结果计数。
	MediaAllocations MediaAllocationSnapshot
	// MediaNodes 是注册表中每个媒体节点的当前负载；由采集时查询共享库得到。
	MediaNodes []MediaNodeSnapshot
}

// MediaNodeSnapshot 是单个媒体节点的负载与容量快照。
type MediaNodeSnapshot struct {
	NodeID             string
	ActiveChannels     int64
	InboundBitrateKbps int64
	EndpointsUsed      int64
	EndpointCapacity   int64
}

// FTP1078Snapshot 是 1078 FTP 链路的累计计数。
type FTP1078Snapshot struct {
	DoneAnomaly       int64
	ControlPushFailed int64
}

// GatewayNodeSnapshot 是网关节点的存活水位。
type GatewayNodeSnapshot struct {
	Online  int64
	Offline int64
	Expired int64
}

// UplinkSnapshot 是上行出口的累计计数与当前水位。
type UplinkSnapshot struct {
	Delivered int64
	Failed    int64
	Timeouts  int64
	Dropped   int64
	Rejected  int64
	InFlight  int64
	// ShardQueues 是每个 phone 分片队列的当前深度，下标即分片号。
	ShardQueues []int
}

// Check 是一条带名称的就绪检查。
type Check struct {
	Name string
	Fn   func(context.Context) error
}

// Degradation 表示检查通过但环境处于降级状态。
//
// 典型场景：集群模式使用 cluster.allowEmbeddedStorage 的 SQLite。
// 该配置只允许本地联调，进程仍可服务，但 /readyz 必须暴露 degraded，
// 避免被误当成可以投入生产的部署形态。
type Degradation struct {
	Reason string
}

// Error 实现 error；降级不是失败，调用方需用 IsDegraded 判定。
func (d *Degradation) Error() string { return d.Reason }

// Degraded 构造一条降级原因。
func Degraded(reason string) error { return &Degradation{Reason: reason} }

// Result 是单条检查的执行结果。
type Result struct {
	Name string
	Err  error
	// Degraded 为 true 表示检查通过但环境处于降级状态。
	Degraded bool
}

// OK 返回检查是否未失败；降级仍算通过。
func (r Result) OK() bool { return r.Err == nil || r.Degraded }

// IsDegraded 返回该检查是否处于降级状态。
func (r Result) IsDegraded() bool { return r.Degraded }

// Provider 组合计数器、就绪检查与指标采集函数。
// 所有字段都可能为空：未启用对应组件时跳过该项，而不是判定失败。
type Provider struct {
	Metrics *Metrics
	Checks  []Check
	Collect func(context.Context) Snapshot
	// Role 是进程角色，写入指标的 role 标签。
	Role Role
	// Groups 是本次进程要输出的指标组；为空时输出全部（仅建议测试使用）。
	Groups []Group
}

// Ready 依次执行就绪检查；单条检查失败不阻断其余检查，便于一次性定位问题。
func (p *Provider) Ready(ctx context.Context) []Result {
	if p == nil {
		return nil
	}
	results := make([]Result, 0, len(p.Checks))
	for _, check := range p.Checks {
		if check.Fn == nil {
			continue
		}
		err := check.Fn(ctx)
		result := Result{Name: check.Name, Err: err}
		if err != nil {
			var degradation *Degradation
			result.Degraded = errors.As(err, &degradation)
		}
		results = append(results, result)
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	return results
}

// Snapshot 采集当前指标快照，并补上本包持有的计数器。
func (p *Provider) Snapshot(ctx context.Context) Snapshot {
	var snapshot Snapshot
	if p == nil {
		return snapshot
	}
	if p.Collect != nil {
		snapshot = p.Collect(ctx)
	}
	snapshot.Role = p.Role
	snapshot.Groups = p.Groups
	snapshot.AckTimeouts = p.Metrics.AckTimeouts()
	snapshot.Retention = p.Metrics.RetentionSnapshot()
	snapshot.Orphan = p.Metrics.OrphanSnapshot()
	snapshot.TerminalReply = p.Metrics.TerminalReplySnapshot()
	snapshot.UplinkEvent = p.Metrics.UplinkEventSnapshot()
	snapshot.AutoUploadSkipped = p.Metrics.AutoUploadSkipped()
	snapshot.ClusterEvents = p.Metrics.ClusterEventSnapshot()
	snapshot.ClockSkew = p.Metrics.ClockSkewSnapshot()
	snapshot.FTP1078 = FTP1078Snapshot{
		DoneAnomaly:       p.Metrics.FTP1078DoneAnomaly(),
		ControlPushFailed: p.Metrics.FTPControlPushFailed(),
	}
	snapshot.MediaAllocations = p.Metrics.MediaAllocationSnapshot()
	return snapshot
}

// hasGroup 判断快照是否登记了给定指标组；未登记任何组时输出全部，便于单测与诊断。
func (s Snapshot) hasGroup(group Group) bool {
	if len(s.Groups) == 0 {
		return true
	}
	for _, registered := range s.Groups {
		if registered == group {
			return true
		}
	}
	return false
}

// writeSample 生成一条带 role 与附加标签的样本行。
func writeSample(name string, role Role, value string, extra ...string) string {
	labels := make([]string, 0, len(extra)+1)
	labels = append(labels, fmt.Sprintf("role=%q", string(role)))
	labels = append(labels, extra...)
	return name + "{" + strings.Join(labels, ",") + "} " + value
}

// mediaStreamScope 区分本地媒体与远程聚合：control 汇总远端节点，其余角色看本进程。
func mediaStreamScope(role Role) string {
	if role == RoleControl {
		return "remote"
	}
	return "local"
}

// WritePrometheus 以 Prometheus 文本 exposition 格式输出指标。
// 只输出 Snapshot.Groups 登记的指标组；所有序列都带 role 标签。
func WritePrometheus(w io.Writer, snapshot Snapshot) error {
	role := snapshot.Role
	if role == "" {
		role = RoleUnknown
	}
	snapshot.Role = role

	mediaScope := fmt.Sprintf("scope=%q", mediaStreamScope(role))
	fixed := []struct {
		group  Group
		name   string
		help   string
		kind   string
		value  any
		labels []string
	}{
		{GroupSessions, "jt808_sessions_connected", "Current terminal sessions holding a live connection.", "gauge", snapshot.ConnectedSessions, nil},
		{GroupSessions, "jt808_ack_pending", "Downlink messages waiting for a terminal acknowledgement.", "gauge", snapshot.AckPending, nil},
		{GroupSessions, "jt808_ack_timeouts_total", "Downlink messages whose acknowledgement retransmissions were exhausted.", "counter", snapshot.AckTimeouts, nil},
		{GroupOutbox, "jt808_outbox_pending", "Commands still pending in the downlink outbox.", "gauge", snapshot.OutboxPending, nil},
		{GroupOutbox, "jt808_outbox_expired", "Pending outbox commands past their expiry time.", "gauge", snapshot.OutboxExpired, nil},
		{GroupMediaStreams, "jt808_media_streams", "Active 1078 media streams.", "gauge", snapshot.MediaStreams, []string{mediaScope}},
		{GroupAttachments, "jt808_attachments_active", "Attachment files currently being assembled.", "gauge", snapshot.AttachmentsActive, []string{`scope="local"`}},
		{GroupAttachments, "jt808_attachments_completed_total", "Attachment files completed since process start.", "counter", snapshot.AttachmentsCompleted, []string{`scope="local"`}},
		{GroupMediaFiles, "jt808_media_files", "Media files persisted from 0x0801 uploads.", "gauge", snapshot.MediaFiles, nil},
		{GroupMediaFiles, "jt808_media_file_bytes", "Total bytes occupied by persisted 0x0801 media files.", "gauge", snapshot.MediaFileBytes, nil},
		{GroupUplinkSink, "jt808_uplink_delivered_total", "Uplink events accepted by the configured sink.", "counter", snapshot.Uplink.Delivered, nil},
		{GroupUplinkSink, "jt808_uplink_failed_total", "Uplink events whose sink delivery failed.", "counter", snapshot.Uplink.Failed, nil},
		{GroupUplinkSink, "jt808_uplink_timeouts_total", "Uplink events whose sink delivery timed out.", "counter", snapshot.Uplink.Timeouts, nil},
		{GroupUplinkSink, "jt808_uplink_dropped_total", "Uplink events dropped by the sink queue.", "counter", snapshot.Uplink.Dropped, nil},
		{GroupUplinkSink, "jt808_uplink_rejected_total", "Confirm-before-ack events rejected due to in-flight limits.", "counter", snapshot.Uplink.Rejected, nil},
		{GroupUplinkSink, "jt808_uplink_in_flight", "Confirm-before-ack uplink deliveries in flight.", "gauge", snapshot.Uplink.InFlight, nil},
		{GroupUplinkSink, "jt808_uplink_oversized_total", "Uplink events dropped because the message body exceeded maxBodyBytes.", "counter", snapshot.UplinkEvent.Oversized, nil},
		{GroupUplinkEvents, "jt808_media_type_rejected_total", "0x0801 uploads rejected because the media type is not an image.", "counter", snapshot.UplinkEvent.MediaTypeRejected, nil},
		{GroupUplinkEvents, "jt808_storage_commit_failed_total", "Media files written but not confirmed as committed.", "counter", snapshot.UplinkEvent.StorageCommitFailed, nil},
		{GroupAttachmentTrigger, "jt808_attachment_trigger_skipped_total", "0x9208 automatic upload triggers skipped because gateway and control are in separate processes.", "counter", snapshot.AutoUploadSkipped, nil},
		{GroupGatewayNodes, "jt808_gateway_nodes_online", "Gateway nodes currently online and not expired.", "gauge", snapshot.GatewayNodes.Online, nil},
		{GroupGatewayNodes, "jt808_gateway_nodes_offline", "Gateway nodes explicitly deregistered.", "gauge", snapshot.GatewayNodes.Offline, nil},
		{GroupGatewayNodes, "jt808_gateway_nodes_expired", "Gateway nodes still marked online but past their expiry time.", "gauge", snapshot.GatewayNodes.Expired, nil},
		{GroupDownlinkDirectory, "jt808_downlink_directory_hit_total", "Downlink requests resolved to a live gateway via the session directory.", "counter", snapshot.ClusterEvents.DownlinkDirectoryHits, nil},
		{GroupDownlinkDirectory, "jt808_downlink_offline_total", "Downlink requests returned offline because no live gateway owns the session.", "counter", snapshot.ClusterEvents.DownlinkOffline, nil},
		{GroupFencing, "jt808_uplink_fenced_total", "Uplink events dropped because their generation is behind the session directory.", "counter", snapshot.ClusterEvents.UplinkFenced, nil},
		{GroupFencing, "jt808_gateway_node_fenced_total", "Gateway node heartbeats rejected because the instance was superseded.", "counter", snapshot.ClusterEvents.GatewayNodeFenced, nil},
		{GroupClockSkew, "jt808_clock_skew_ms", "Observed skew between the process clock and the database clock in milliseconds; observation only.", "gauge", snapshot.ClockSkew.SkewMillis, nil},
		{GroupClockSkew, "jt808_clock_skew_alerts_total", "Clock skew probe runs whose absolute skew exceeded the alert threshold.", "counter", snapshot.ClockSkew.Alerts, nil},
		{GroupFTP1078, "jt808_ftp1078_done_anomaly_total", "1078 FTP uploads whose .done manifest exists but segments are not contiguous.", "counter", snapshot.FTP1078.DoneAnomaly, nil},
		{GroupFTP1078, "jt808_ftp1078_control_push_failed_total", "0x9207 control pushes to attachment nodes that failed after retries.", "counter", snapshot.FTP1078.ControlPushFailed, nil},
		{GroupMediaAllocations, "jt808_media_allocations_no_node_total", "Media endpoint requests rejected because no media node had capacity.", "counter", snapshot.MediaAllocations.NoNode, nil},
		{GroupMediaAllocations, "jt808_media_allocations_failed_total", "Media endpoint requests where every candidate node failed to create a session.", "counter", snapshot.MediaAllocations.Failed, nil},
	}
	for _, line := range fixed {
		if !snapshot.hasGroup(line.group) {
			continue
		}
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s\n",
			line.name, line.help, line.name, line.kind,
			writeSample(line.name, role, fmt.Sprint(line.value), line.labels...)); err != nil {
			return err
		}
	}
	if snapshot.hasGroup(GroupUplinkSink) {
		if err := writeUplinkQueuePrometheus(w, role, snapshot.Uplink.ShardQueues); err != nil {
			return err
		}
	}
	if snapshot.hasGroup(GroupRetention) {
		if err := writeRetentionPrometheus(w, role, snapshot.Retention); err != nil {
			return err
		}
	}
	if snapshot.hasGroup(GroupTerminalReply) {
		if err := writeTerminalReplyPrometheus(w, role, snapshot.TerminalReply); err != nil {
			return err
		}
	}
	if snapshot.hasGroup(GroupMediaNodes) {
		if err := writeMediaNodePrometheus(w, role, snapshot.MediaNodes); err != nil {
			return err
		}
	}
	if snapshot.hasGroup(GroupOrphan) {
		return writeOrphanPrometheus(w, role, snapshot.Orphan)
	}
	return nil
}

// writeMediaNodePrometheus 输出每个媒体节点的负载与端点占用。
// 单值聚合无法反映分配策略看到的拓扑，因此按节点打标签。
func writeMediaNodePrometheus(w io.Writer, role Role, nodes []MediaNodeSnapshot) error {
	if len(nodes) == 0 {
		return nil
	}
	metrics := []struct {
		name  string
		help  string
		value func(MediaNodeSnapshot) int64
	}{
		{"jt808_media_node_active_channels", "Active media channels reported by the node heartbeat.", func(n MediaNodeSnapshot) int64 { return n.ActiveChannels }},
		{"jt808_media_node_inbound_kbps", "Inbound media bitrate in kbps reported by the node heartbeat.", func(n MediaNodeSnapshot) int64 { return n.InboundBitrateKbps }},
		{"jt808_media_node_endpoints_used", "Media endpoints reserved by control on the node.", func(n MediaNodeSnapshot) int64 { return n.EndpointsUsed }},
		{"jt808_media_node_endpoints_capacity", "Media endpoint capacity configured on the node.", func(n MediaNodeSnapshot) int64 { return n.EndpointCapacity }},
	}
	for _, metric := range metrics {
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", metric.name, metric.help, metric.name); err != nil {
			return err
		}
		for _, node := range nodes {
			if _, err := fmt.Fprintf(w, "%s\n",
				writeSample(metric.name, role, fmt.Sprint(metric.value(node)), fmt.Sprintf("node=%q", node.NodeID))); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeUplinkQueuePrometheus 输出每个 phone 分片的队列深度。
// 出口按 phone 哈希分片，单一 queue_depth 无法反映实际拓扑，因此按分片打标签。
func writeUplinkQueuePrometheus(w io.Writer, role Role, depths []int) error {
	if len(depths) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_uplink_queue_depth Uplink events waiting in each sink shard queue.\n"+
			"# TYPE jt808_uplink_queue_depth gauge\n"); err != nil {
		return err
	}
	for shard, depth := range depths {
		if _, err := fmt.Fprintf(w, "%s\n",
			writeSample("jt808_uplink_queue_depth", role, strconv.Itoa(depth), fmt.Sprintf("shard=%q", strconv.Itoa(shard)))); err != nil {
			return err
		}
	}
	return nil
}

// writeTerminalReplyPrometheus 输出终端应答处理结果的累计计数。
// duplicate 表示与终态一致的重复应答；late 表示迟到或与终态矛盾的应答。
func writeTerminalReplyPrometheus(w io.Writer, role Role, snapshot TerminalReplySnapshot) error {
	lines := []struct {
		outcome string
		value   int64
	}{
		{"acked", snapshot.Acked},
		{"failed", snapshot.Failed},
		{"retry_scheduled", snapshot.RetryScheduled},
		{"duplicate", snapshot.Duplicate},
		{"late", snapshot.Late},
		{"unmatched", snapshot.Unmatched},
		{"ignored", snapshot.Ignored},
	}
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_terminal_reply_total Terminal replies handled by outcome.\n"+
			"# TYPE jt808_terminal_reply_total counter\n"); err != nil {
		return err
	}
	for _, line := range lines {
		if _, err := fmt.Fprintf(w, "%s\n",
			writeSample("jt808_terminal_reply_total", role, fmt.Sprint(line.value),
				fmt.Sprintf("outcome=%q", line.outcome))); err != nil {
			return err
		}
	}
	return nil
}

// writeOrphanPrometheus 输出孤儿文件扫描的累计指标与最近一次运行信息。
func writeOrphanPrometheus(w io.Writer, role Role, snapshot OrphanSnapshot) error {
	for _, line := range []struct {
		name  string
		help  string
		value int64
	}{
		{"jt808_orphan_files_scanned_total", "Files examined by the orphan media scan.", snapshot.Scanned},
		{"jt808_orphan_files_deleted_total", "Orphan media files deleted by the scan.", snapshot.Deleted},
		{"jt808_orphan_files_skipped_total", "Files skipped by the orphan scan (recent, temporary or still referenced).", snapshot.Skipped},
		{"jt808_orphan_scan_failures_total", "Errors encountered by the orphan media scan.", snapshot.Failures},
	} {
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n%s\n",
			line.name, line.help, line.name, writeSample(line.name, role, fmt.Sprint(line.value))); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_orphan_scan_last_run_timestamp_seconds Unix timestamp of the last orphan media scan.\n"+
			"# TYPE jt808_orphan_scan_last_run_timestamp_seconds gauge\n%s\n",
		writeSample("jt808_orphan_scan_last_run_timestamp_seconds", role,
			strconv.FormatFloat(float64(snapshot.LastRunUnixMilli)/1000, 'f', -1, 64))); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_orphan_scan_last_run_duration_seconds Duration of the last orphan media scan.\n"+
			"# TYPE jt808_orphan_scan_last_run_duration_seconds gauge\n%s\n",
		writeSample("jt808_orphan_scan_last_run_duration_seconds", role,
			strconv.FormatFloat(snapshot.LastRunDuration.Seconds(), 'f', -1, 64))); err != nil {
		return err
	}
	return nil
}

// retentionMetricCategories 是清理指标的固定输出顺序，保证 exposition 稳定。
var retentionMetricCategories = []string{
	RetentionCategoryLocations,
	RetentionCategoryAlarms,
	RetentionCategoryMediaFiles,
	RetentionCategoryMediaCaptures,
	RetentionCategoryMediaSearchResults,
	RetentionCategoryRecordingSegments,
}

// writeRetentionPrometheus 输出历史数据清理任务的累计指标。
func writeRetentionPrometheus(w io.Writer, role Role, snapshot RetentionSnapshot) error {
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_retention_deleted_total Rows deleted by the historical retention cleanup.\n"+
			"# TYPE jt808_retention_deleted_total counter\n"); err != nil {
		return err
	}
	for _, category := range retentionMetricCategories {
		if _, err := fmt.Fprintf(w, "%s\n",
			writeSample("jt808_retention_deleted_total", role, fmt.Sprint(snapshot.Deleted[category]),
				fmt.Sprintf("category=%q", category))); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_retention_failures_total Failed batches by the historical retention cleanup.\n"+
			"# TYPE jt808_retention_failures_total counter\n"); err != nil {
		return err
	}
	for _, category := range retentionMetricCategories {
		if _, err := fmt.Fprintf(w, "%s\n",
			writeSample("jt808_retention_failures_total", role, fmt.Sprint(snapshot.Failures[category]),
				fmt.Sprintf("category=%q", category))); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_retention_last_run_timestamp_seconds Unix timestamp of the last retention cleanup run.\n"+
			"# TYPE jt808_retention_last_run_timestamp_seconds gauge\n%s\n",
		writeSample("jt808_retention_last_run_timestamp_seconds", role,
			strconv.FormatFloat(float64(snapshot.LastRunUnixMilli)/1000, 'f', -1, 64))); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w,
		"# HELP jt808_retention_last_run_duration_seconds Duration of the last retention cleanup run.\n"+
			"# TYPE jt808_retention_last_run_duration_seconds gauge\n%s\n",
		writeSample("jt808_retention_last_run_duration_seconds", role,
			strconv.FormatFloat(snapshot.LastRunDuration.Seconds(), 'f', -1, 64))); err != nil {
		return err
	}
	return nil
}

// OutboxStats 返回 outbox 中 pending 与已过期待投的命令数量，用于就绪判定与指标。
// now 由调用方从进程时钟取得，保证多副本判定口径一致。
func OutboxStats(ctx context.Context, commands repository.CommandRepository, now time.Time) (pending, expired int, err error) {
	if commands == nil {
		return 0, 0, nil
	}
	stats, err := commands.PendingStats(ctx, now)
	if err != nil {
		return 0, 0, err
	}
	return stats.Pending, stats.Expired, nil
}

// CheckOutboxBacklog 在过期 pending 命令超过 threshold 时返回错误。
func CheckOutboxBacklog(ctx context.Context, commands repository.CommandRepository, now time.Time, threshold int) error {
	_, expired, err := OutboxStats(ctx, commands, now)
	if err != nil {
		return err
	}
	if threshold > 0 && expired >= threshold {
		return fmt.Errorf("%d pending commands are past their expiry", expired)
	}
	return nil
}

// CheckWritableDir 校验目录存在且可写入，用于发现磁盘只读或空间耗尽。
// 探针只创建并删除一个空文件，不保留任何状态。
func CheckWritableDir(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("stat dir %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("path %s is not a directory", dir)
	}
	probe, err := os.CreateTemp(dir, ".jt808-ready-*")
	if err != nil {
		return fmt.Errorf("create probe file in %s: %w", dir, err)
	}
	name := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(name)
	if closeErr != nil {
		return fmt.Errorf("close probe file %s: %w", name, closeErr)
	}
	if removeErr != nil {
		return fmt.Errorf("remove probe file %s: %w", name, removeErr)
	}
	return nil
}
