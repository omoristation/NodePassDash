package api

import (
	"path/filepath"
	"testing"

	"NodePassDash/internal/endpoint"
	"NodePassDash/internal/models"
	"NodePassDash/internal/nodepass"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func syncTestStrPtr(s string) *string { return &s }

func syncTestTunnel(id int64, instanceID, name string, typ models.TunnelType, cmd string) models.Tunnel {
	t := models.Tunnel{
		ID:          id,
		EndpointID:  1,
		Name:        name,
		Type:        typ,
		Status:      models.TunnelStatusRunning,
		CommandLine: cmd,
	}
	if instanceID != "" {
		t.InstanceID = syncTestStrPtr(instanceID)
	}
	return t
}

func syncTestContainsInstance(items []SyncItem, instanceID string) bool {
	for _, item := range items {
		if item.InstanceID == instanceID {
			return true
		}
	}
	return false
}

func TestSameTunnelConfig(t *testing.T) {
	cases := []struct {
		name   string
		panel  string
		master string
		want   bool
	}{
		{
			name:   "master may add default params",
			panel:  "server://1.2.3.4:23456/127.0.0.1:34402",
			master: "server://1.2.3.4:23456/127.0.0.1:34402?log=info&tls=1&type=0",
			want:   true,
		},
		{
			name:   "query order does not matter",
			panel:  "client://10.0.0.1:1234/10.0.0.2:5678?min=2&max=10",
			master: "client://10.0.0.1:1234/10.0.0.2:5678?max=10&min=2",
			want:   true,
		},
		{
			name:   "different rate is a different config",
			panel:  "client://10.0.0.1:1234/10.0.0.2:5678?rate=10",
			master: "client://10.0.0.1:1234/10.0.0.2:5678?rate=20",
			want:   false,
		},
		{
			name:   "panel explicit pool type must match",
			panel:  "server://a:1/b:2?type=3",
			master: "server://a:1/b:2?type=0",
			want:   false,
		},
		{
			name:   "panel explicit log must match",
			panel:  "server://a:1/b:2?log=debug",
			master: "server://a:1/b:2?log=info",
			want:   false,
		},
		{
			name:   "master extra non-default param is a different config",
			panel:  "client://10.0.0.1:1234/10.0.0.2:5678",
			master: "client://10.0.0.1:1234/10.0.0.2:5678?rate=10",
			want:   false,
		},
		{
			name:   "different target is a different config",
			panel:  "server://a:1/b:2",
			master: "server://a:1/c:2",
			want:   false,
		},
		{
			name:   "different password is a different config",
			panel:  "client://secret@a:1/b:2",
			master: "client://other@a:1/b:2",
			want:   false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sameTunnelConfig(c.panel, c.master); got != c.want {
				t.Errorf("sameTunnelConfig(%q, %q) = %v, want %v", c.panel, c.master, got, c.want)
			}
		})
	}
}

func TestBuildSyncPreviewDirections(t *testing.T) {
	master := []nodepass.InstanceResult{
		{ID: "m1", Type: "server", Status: "running", URL: "server://a:1/b:2?log=info", Alias: syncTestStrPtr("srv")},
		{ID: "m2", Type: "client", Status: "running", URL: "client://c:3/d:4"},
	}
	panel := []models.Tunnel{
		syncTestTunnel(10, "m1", "srv", models.TunnelModeServer, "server://a:1/b:2"),
		syncTestTunnel(11, "old", "cli", models.TunnelModeClient, "client://c:3/d:4"),
		syncTestTunnel(12, "old2", "ghost", models.TunnelModeClient, ""),
	}

	preview := buildSyncPreview(1, "ep", master, panel)

	// 主控 → 面板：m2 不在面板，pull 会新增；m1 已存在，更新。
	if !syncTestContainsInstance(preview.Pull.Create, "m2") || len(preview.Pull.Create) != 1 {
		t.Fatalf("pull.create = %+v, want only m2", preview.Pull.Create)
	}
	if !syncTestContainsInstance(preview.Pull.Update, "m1") || len(preview.Pull.Update) != 1 {
		t.Fatalf("pull.update = %+v, want only m1", preview.Pull.Update)
	}
	if len(preview.Pull.Delete) != 2 {
		t.Fatalf("pull.delete = %+v, want rows 11 and 12", preview.Pull.Delete)
	}
	if preview.Pull.DeleteBlocked {
		t.Fatal("deleteBlocked should be false when the master has instances")
	}

	// 面板 → 主控：m1 已存在跳过；row 11 应认领主控上的 m2；row 12 缺少配置行。
	if len(preview.Push.Skip) != 1 || !syncTestContainsInstance(preview.Push.Skip, "m1") {
		t.Fatalf("push.skip = %+v, want only m1", preview.Push.Skip)
	}
	if len(preview.Push.Create) != 1 || preview.Push.Create[0].TunnelID != 11 {
		t.Fatalf("push.create = %+v, want row 11", preview.Push.Create)
	}
	if got := preview.Push.Create[0].AdoptInstanceID; got != "m2" {
		t.Fatalf("adoptInstanceId = %q, want m2", got)
	}
	if len(preview.Push.CannotPush) != 1 || preview.Push.CannotPush[0].TunnelID != 12 {
		t.Fatalf("push.cannotPush = %+v, want row 12", preview.Push.CannotPush)
	}
	// m2 已被 row 11 认领，不应再出现在“主控独有”里。
	if len(preview.Push.MasterOnly) != 0 {
		t.Fatalf("push.masterOnly = %+v, want empty", preview.Push.MasterOnly)
	}
}

func TestBuildSyncPreviewEmptyMasterBlocksDeletion(t *testing.T) {
	panel := []models.Tunnel{
		syncTestTunnel(1, "old1", "a", models.TunnelModeServer, "server://a:1/b:2"),
		syncTestTunnel(2, "old2", "b", models.TunnelModeClient, "client://c:3/d:4"),
	}

	preview := buildSyncPreview(1, "ep", nil, panel)

	if !preview.Pull.DeleteBlocked {
		t.Fatal("deleteBlocked should be true when the master returns no instances")
	}
	if len(preview.Pull.Delete) != 2 {
		t.Fatalf("pull.delete = %+v, want both rows", preview.Pull.Delete)
	}
	if len(preview.Warnings) == 0 {
		t.Fatal("expected a warning explaining the empty master")
	}
	// 推送方向应该能看到两条待创建记录。
	if len(preview.Push.Create) != 2 {
		t.Fatalf("push.create = %+v, want both rows", preview.Push.Create)
	}
}

func TestBuildSyncPreviewAmbiguousAdoption(t *testing.T) {
	master := []nodepass.InstanceResult{
		{ID: "m1", Type: "client", Status: "running", URL: "client://c:3/d:4?log=info"},
		{ID: "m2", Type: "client", Status: "running", URL: "client://c:3/d:4?log=warn"},
	}
	panel := []models.Tunnel{
		syncTestTunnel(1, "old", "a", models.TunnelModeClient, "client://c:3/d:4"),
	}

	preview := buildSyncPreview(1, "ep", master, panel)

	if len(preview.Push.Create) != 0 {
		t.Fatalf("push.create = %+v, want none when adoption is ambiguous", preview.Push.Create)
	}
	if len(preview.Push.CannotPush) != 1 {
		t.Fatalf("push.cannotPush = %+v, want the ambiguous row", preview.Push.CannotPush)
	}
	if len(preview.Push.MasterOnly) != 2 {
		t.Fatalf("push.masterOnly = %+v, want both master instances", preview.Push.MasterOnly)
	}
}

func openSyncTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "sync-test.db")
	gdb, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	// many2many 关联会先把 tunnel_groups 建成为只有两列（无 id/created_at）的连接表，
	// 之后 AutoMigrate 不会补齐模型字段。测试里按实际模型结构预先建表。
	if err := gdb.Exec(`CREATE TABLE IF NOT EXISTS tunnel_groups (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tunnel_id INTEGER NOT NULL,
		group_id INTEGER NOT NULL,
		created_at DATETIME
	)`).Error; err != nil {
		t.Fatalf("create tunnel_groups: %v", err)
	}
	if err := gdb.AutoMigrate(
		&models.Endpoint{},
		&models.Tunnel{},
		&models.TunnelOperationLog{},
		&models.TunnelGroup{},
		&models.Group{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := gdb.Create(&models.Endpoint{
		ID: 1, Name: "ep", URL: "http://127.0.0.1:1", APIPath: "/api", APIKey: "k",
	}).Error; err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	return gdb
}

func TestAttachInstanceToTunnelUpdatesInPlace(t *testing.T) {
	db := openSyncTestDB(t)
	h := &EndpointHandler{endpointService: endpoint.NewService(db)}

	row := syncTestTunnel(0, "old", "keep", models.TunnelModeClient, "client://a:1/b:2")
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("create row: %v", err)
	}

	got, err := h.attachInstanceToTunnel(db, row, "new")
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if got.ID != row.ID {
		t.Fatalf("row ID changed: got %d, want %d", got.ID, row.ID)
	}

	var reloaded models.Tunnel
	if err := db.First(&reloaded, row.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.InstanceID == nil || *reloaded.InstanceID != "new" {
		t.Fatalf("instance_id = %v, want new", reloaded.InstanceID)
	}
	if reloaded.Name != "keep" {
		t.Fatalf("name = %q, want keep", reloaded.Name)
	}
}

func TestAttachInstanceToTunnelMergesSSERow(t *testing.T) {
	db := openSyncTestDB(t)
	h := &EndpointHandler{endpointService: endpoint.NewService(db)}

	oldRow := syncTestTunnel(0, "old", "keep", models.TunnelModeClient, "client://a:1/b:2")
	oldRow.Sorts = 7
	oldRow.EnableLogStore = true
	if err := db.Create(&oldRow).Error; err != nil {
		t.Fatalf("create old row: %v", err)
	}

	group := models.Group{Name: "g1"}
	if err := db.Create(&group).Error; err != nil {
		t.Fatalf("create group: %v", err)
	}
	if err := db.Create(&models.TunnelGroup{TunnelID: oldRow.ID, GroupID: group.ID}).Error; err != nil {
		t.Fatalf("create tunnel_group: %v", err)
	}
	logName := "op"
	if err := db.Create(&models.TunnelOperationLog{
		TunnelID: &oldRow.ID, TunnelName: "keep", Action: models.OperationActionCreate, Status: "success", Message: &logName,
	}).Error; err != nil {
		t.Fatalf("create operation log: %v", err)
	}

	// SSE create 事件已经先插入了一条相同 instance_id 的新行。
	sseRow := syncTestTunnel(0, "new", "", models.TunnelModeClient, "client://a:1/b:2")
	sseRow.Sorts = 0
	if err := db.Create(&sseRow).Error; err != nil {
		t.Fatalf("create sse row: %v", err)
	}

	got, err := h.attachInstanceToTunnel(db, oldRow, "new")
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if got.ID != sseRow.ID {
		t.Fatalf("merged row ID = %d, want SSE row %d", got.ID, sseRow.ID)
	}

	var oldCount int64
	db.Model(&models.Tunnel{}).Where("id = ?", oldRow.ID).Count(&oldCount)
	if oldCount != 0 {
		t.Fatalf("old row still exists")
	}

	var merged models.Tunnel
	if err := db.First(&merged, sseRow.ID).Error; err != nil {
		t.Fatalf("reload merged row: %v", err)
	}
	if merged.Name != "keep" || merged.Sorts != 7 {
		t.Fatalf("merged row name/sorts = %q/%d, want keep/7", merged.Name, merged.Sorts)
	}

	var groupCount int64
	db.Model(&models.TunnelGroup{}).Where("tunnel_id = ? AND group_id = ?", sseRow.ID, group.ID).Count(&groupCount)
	if groupCount != 1 {
		t.Fatalf("group association not moved, count=%d", groupCount)
	}

	var logCount int64
	db.Model(&models.TunnelOperationLog{}).Where("tunnel_id = ?", sseRow.ID).Count(&logCount)
	if logCount == 0 {
		t.Fatalf("operation log not moved")
	}
}

func TestShouldPushOnSync(t *testing.T) {
	cases := []struct {
		master int
		panel  int
		want   bool
	}{
		{master: 0, panel: 3, want: true},  // 新装主控 + 面板有记录 → 推送
		{master: 0, panel: 0, want: false}, // 两边都空
		{master: 2, panel: 3, want: false}, // 主控有实例 → 保持原有拉取逻辑
		{master: 1, panel: 0, want: false},
	}
	for _, c := range cases {
		if got := shouldPushOnSync(c.master, c.panel); got != c.want {
			t.Errorf("shouldPushOnSync(%d, %d) = %v, want %v", c.master, c.panel, got, c.want)
		}
	}
}
