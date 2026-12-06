package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	log "NodePassDash/internal/log"
	"NodePassDash/internal/models"
	"NodePassDash/internal/nodepass"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 同步实例（对账）相关逻辑。
//
// 设计原则：主控实例列表只说明“主控上现在有什么”，不直接等于“面板记录该不该删”。
// 面板的 tunnels 表是实例配置的账本，因此：
//   - 拉取（主控 → 面板）的删除必须经过预览确认；主控返回 0 个实例时一律拒绝删除；
//   - 推送（面板 → 主控）只为“主控上不存在的记录”创建实例，不删除、不覆盖主控已有实例。

// SyncItem 对账中的一条实例/隧道记录（用于预览展示）。
type SyncItem struct {
	TunnelID        int64  `json:"tunnelId,omitempty"`        // 面板记录 ID，主控独有时为 0
	InstanceID      string `json:"instanceId,omitempty"`      // 主控实例 ID
	Name            string `json:"name,omitempty"`            // 面板名称或主控别名
	Type            string `json:"type,omitempty"`            // client/server
	Status          string `json:"status,omitempty"`          // running/stopped/...
	CommandLine     string `json:"commandLine,omitempty"`     // 面板保存的配置行
	AdoptInstanceID string `json:"adoptInstanceId,omitempty"` // 推送时可认领的主控实例 ID
	Note            string `json:"note,omitempty"`            // 无法执行的原因
}

// SyncPullDiff 主控 → 面板的差异。
type SyncPullDiff struct {
	Create        []SyncItem `json:"create"`        // 主控有、面板没有：将新增到面板
	Update        []SyncItem `json:"update"`        // 两边都有：将更新运行时信息
	Delete        []SyncItem `json:"delete"`        // 面板有、主控没有：将从面板删除
	DeleteBlocked bool       `json:"deleteBlocked"` // 主控返回 0 个实例时禁止删除
}

// SyncPushDiff 面板 → 主控的差异。
type SyncPushDiff struct {
	Create     []SyncItem `json:"create"`     // 面板有、主控没有：将创建到主控
	Skip       []SyncItem `json:"skip"`       // 两边都有：跳过
	MasterOnly []SyncItem `json:"masterOnly"` // 主控有、面板没有：不处理
	CannotPush []SyncItem `json:"cannotPush"` // 缺少配置行等无法推送的记录
}

// SyncPreview 同步预览。
type SyncPreview struct {
	EndpointID   int64        `json:"endpointId"`
	EndpointName string       `json:"endpointName,omitempty"`
	MasterTotal  int          `json:"masterTotal"`
	PanelTotal   int          `json:"panelTotal"`
	Pull         SyncPullDiff `json:"pull"`
	Push         SyncPushDiff `json:"push"`
	Warnings     []string     `json:"warnings,omitempty"`
}

// SyncApplyItem 单条执行结果。
type SyncApplyItem struct {
	TunnelID   int64  `json:"tunnelId,omitempty"`
	InstanceID string `json:"instanceId,omitempty"`
	Name       string `json:"name,omitempty"`
	Action     string `json:"action"` // created|updated|deleted|adopted|skipped|failed
	Reason     string `json:"reason,omitempty"`
}

// SyncApplyResult 同步执行汇总。
type SyncApplyResult struct {
	Direction string          `json:"direction"`
	Created   int             `json:"created"`
	Updated   int             `json:"updated"`
	Deleted   int             `json:"deleted"`
	Adopted   int             `json:"adopted"`
	Skipped   int             `json:"skipped"`
	Failed    int             `json:"failed"`
	Warning   string          `json:"warning,omitempty"`
	Results   []SyncApplyItem `json:"results,omitempty"`
}

// isMasterDefaultParam 是主控 EnhanceURL 会按自身设置补全的参数。
// 只有“面板没写、主控补了默认值”时才允许不同；面板显式写了别的值仍然算不同配置。
func isMasterDefaultParam(key string) bool {
	switch key {
	case "log", "tls", "crt", "key", "type":
		return true
	default:
		return false
	}
}

// sameTunnelConfig 判断面板保存的配置行与主控返回的实例 URL 是否是同一份配置。
// 主控会补全 log/tls/crt/key/type 等默认参数并重排查询参数，因此按参数集合
// 做方向性比较：面板显式给出的参数必须一致；主控多出来的参数只能是上述默认项。
func sameTunnelConfig(panelURL, masterURL string) bool {
	a := strings.TrimSpace(panelURL)
	b := strings.TrimSpace(masterURL)
	if a == "" || b == "" {
		return a == b
	}
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return a == b
	}
	if ua.Scheme != ub.Scheme || ua.Host != ub.Host || ua.Path != ub.Path {
		return false
	}
	if ua.User.String() != ub.User.String() {
		return false
	}
	qa, qb := ua.Query(), ub.Query()
	for key, va := range qa {
		vb, ok := qb[key]
		if !ok || strings.Join(va, ",") != strings.Join(vb, ",") {
			return false
		}
	}
	for key := range qb {
		if _, ok := qa[key]; ok {
			continue
		}
		if !isMasterDefaultParam(key) {
			return false
		}
	}
	return true
}

// usableMasterInstances 过滤掉空 ID / 空类型的条目（后者通常是系统信息事件）。
func usableMasterInstances(master []nodepass.InstanceResult) []nodepass.InstanceResult {
	out := make([]nodepass.InstanceResult, 0, len(master))
	for _, inst := range master {
		if inst.ID == "" || inst.Type == "" {
			continue
		}
		out = append(out, inst)
	}
	return out
}

func masterSyncItem(inst nodepass.InstanceResult) SyncItem {
	item := SyncItem{
		InstanceID:  inst.ID,
		Type:        inst.Type,
		Status:      inst.Status,
		CommandLine: inst.URL,
	}
	if inst.Alias != nil {
		item.Name = *inst.Alias
	}
	return item
}

func panelSyncItem(row models.Tunnel) SyncItem {
	item := SyncItem{
		TunnelID:    row.ID,
		Name:        row.Name,
		Type:        string(row.Type),
		Status:      string(row.Status),
		CommandLine: row.CommandLine,
	}
	if row.InstanceID != nil {
		item.InstanceID = *row.InstanceID
	}
	return item
}

// buildSyncPreview 计算双向同步差异。纯函数，便于单元测试。
func buildSyncPreview(endpointID int64, endpointName string, master []nodepass.InstanceResult, panel []models.Tunnel) SyncPreview {
	master = usableMasterInstances(master)
	preview := SyncPreview{
		EndpointID:   endpointID,
		EndpointName: endpointName,
		MasterTotal:  len(master),
		PanelTotal:   len(panel),
	}

	masterByID := make(map[string]nodepass.InstanceResult, len(master))
	for _, inst := range master {
		masterByID[inst.ID] = inst
	}
	panelByInstance := make(map[string]models.Tunnel, len(panel))
	for _, row := range panel {
		if row.InstanceID != nil && *row.InstanceID != "" {
			panelByInstance[*row.InstanceID] = row
		}
	}

	// 主控 → 面板
	for _, inst := range master {
		item := masterSyncItem(inst)
		if _, ok := panelByInstance[inst.ID]; ok {
			preview.Pull.Update = append(preview.Pull.Update, item)
		} else {
			preview.Pull.Create = append(preview.Pull.Create, item)
		}
	}
	for _, row := range panel {
		if row.InstanceID == nil || *row.InstanceID == "" {
			continue
		}
		if _, ok := masterByID[*row.InstanceID]; !ok {
			preview.Pull.Delete = append(preview.Pull.Delete, panelSyncItem(row))
		}
	}
	preview.Pull.DeleteBlocked = len(master) == 0 && len(panel) > 0

	// 面板 → 主控
	claimed := make(map[string]struct{}, len(master))
	candidates := make([]models.Tunnel, 0, len(panel))
	for _, row := range panel {
		if row.InstanceID != nil && *row.InstanceID != "" {
			if _, ok := masterByID[*row.InstanceID]; ok {
				claimed[*row.InstanceID] = struct{}{}
				preview.Push.Skip = append(preview.Push.Skip, panelSyncItem(row))
				continue
			}
		}
		candidates = append(candidates, row)
	}

	for _, row := range candidates {
		item := panelSyncItem(row)
		cmd := strings.TrimSpace(row.CommandLine)
		if cmd == "" {
			item.Note = "面板记录缺少配置行，无法推送到主控"
			preview.Push.CannotPush = append(preview.Push.CannotPush, item)
			continue
		}

		// 幂等：如果主控上已有相同配置的实例（例如上次推送成功但面板没来得及落库），
		// 认领它而不是再创建一个。
		matches := make([]string, 0, 1)
		for _, inst := range master {
			if _, ok := claimed[inst.ID]; ok {
				continue
			}
			if sameTunnelConfig(cmd, inst.URL) {
				matches = append(matches, inst.ID)
			}
		}
		switch len(matches) {
		case 0:
			preview.Push.Create = append(preview.Push.Create, item)
		case 1:
			item.AdoptInstanceID = matches[0]
			claimed[matches[0]] = struct{}{}
			preview.Push.Create = append(preview.Push.Create, item)
		default:
			item.Note = fmt.Sprintf("主控上存在 %d 个相同配置的实例，无法自动认领，已跳过", len(matches))
			preview.Push.CannotPush = append(preview.Push.CannotPush, item)
		}
	}

	for _, inst := range master {
		if _, ok := claimed[inst.ID]; ok {
			continue
		}
		preview.Push.MasterOnly = append(preview.Push.MasterOnly, masterSyncItem(inst))
	}

	if preview.Pull.DeleteBlocked {
		preview.Warnings = append(preview.Warnings,
			"主控未返回任何实例。若这是重装或新换的主控，请使用“面板 → 主控”把面板记录推送上去；拉取不会删除任何记录。")
	}
	if len(preview.Push.CannotPush) > 0 {
		preview.Warnings = append(preview.Warnings,
			fmt.Sprintf("%d 条面板记录无法自动推送到主控，详见推送方向列表。", len(preview.Push.CannotPush)))
	}

	return preview
}

// loadPanelTunnels 读取端点下所有隧道记录。
func (h *EndpointHandler) loadPanelTunnels(endpointID int64) ([]models.Tunnel, error) {
	db := h.endpointService.DB()
	if db == nil {
		return nil, fmt.Errorf("数据库连接不可用")
	}
	var rows []models.Tunnel
	if err := db.Where("endpoint_id = ?", endpointID).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("查询面板实例失败: %v", err)
	}
	return rows, nil
}

// handleSyncPreview 处理同步预览（只读）。
func (h *EndpointHandler) handleSyncPreview(c *gin.Context, endpointID int64) {
	name := ""
	if ep, err := h.endpointService.GetEndpointByID(endpointID); err == nil && ep != nil {
		name = ep.Name
	}

	// 先读面板快照、再拉主控实例：这个顺序下，两次读取之间 SSE 新建的记录
	// 不会出现在面板快照里，不会被误判为“主控上不存在”。
	panel, err := h.loadPanelTunnels(endpointID)
	if err != nil {
		c.JSON(500, gin.H{"success": false, "error": err.Error()})
		return
	}
	master, err := nodepass.GetInstances(endpointID)
	if err != nil {
		c.JSON(400, gin.H{"success": false, "error": "获取主控实例失败: " + err.Error()})
		return
	}

	c.JSON(200, gin.H{"success": true, "data": buildSyncPreview(endpointID, name, master, panel)})
}

// handleSyncApply 执行同步。
func (h *EndpointHandler) handleSyncApply(c *gin.Context, endpointID int64, body map[string]interface{}) {
	direction, _ := body["direction"].(string)

	var (
		result *SyncApplyResult
		err    error
	)
	switch direction {
	case "pull":
		deleteMissing, _ := body["deleteMissing"].(bool)
		force, _ := body["force"].(bool)
		// 预览确认过的那批实例 ID：执行时只删这些，避免两次请求之间主控变化导致多删。
		var confirmed map[string]struct{}
		if raw, ok := body["deleteInstanceIds"].([]interface{}); ok && len(raw) > 0 {
			confirmed = make(map[string]struct{}, len(raw))
			for _, v := range raw {
				if id, ok := v.(string); ok && id != "" {
					confirmed[id] = struct{}{}
				}
			}
		}
		result, err = h.performPullSync(endpointID, deleteMissing, force, confirmed)
	case "push":
		result, err = h.performPushSync(endpointID)
	default:
		c.JSON(400, gin.H{"success": false, "error": "不支持的同步方向"})
		return
	}
	if err != nil {
		c.JSON(400, gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"success": true, "data": result})
}

// syncAfterApply 同步完成后刷新端点计数和系统信息。
func (h *EndpointHandler) syncAfterApply(endpointID int64) {
	go func(id int64) {
		time.Sleep(50 * time.Millisecond)
		updateEndpointTunnelCount(id)
		h.fetchAndUpdateEndpointInfo(id)
	}(endpointID)
}

// performPullSync 主控 → 面板。deleteMissing 为 true 时才删除面板独有记录；
// 主控返回 0 个实例而面板非空时，除非 force=true，否则拒绝删除。
// confirmed 是预览里用户确认删除的实例 ID 集合：非空时只删除这些 ID，
// 预览之后主控上新增/变化的实例不会因为重新对账被顺带删掉。
func (h *EndpointHandler) performPullSync(endpointID int64, deleteMissing, force bool, confirmed map[string]struct{}) (*SyncApplyResult, error) {
	// 先读面板快照、再拉主控实例，避免把两次读取之间 SSE 新建的记录误判为待删除。
	panel, err := h.loadPanelTunnels(endpointID)
	if err != nil {
		return nil, err
	}
	master, err := nodepass.GetInstances(endpointID)
	if err != nil {
		return nil, fmt.Errorf("获取主控实例失败: %v", err)
	}
	master = usableMasterInstances(master)

	result := &SyncApplyResult{Direction: "pull"}
	preview := buildSyncPreview(endpointID, "", master, panel)
	if preview.Pull.DeleteBlocked && deleteMissing && !force {
		return nil, fmt.Errorf("主控返回 0 个实例，但面板中有 %d 条记录。为避免误删，已取消同步；"+
			"若这是重装或新换的主控，请改用“面板 → 主控”把记录推送到主控", len(panel))
	}

	masterIDs := make(map[string]struct{}, len(master))
	for _, inst := range master {
		masterIDs[inst.ID] = struct{}{}
	}

	db := h.endpointService.DB()
	if db == nil {
		return nil, fmt.Errorf("数据库连接不可用")
	}

	err = db.Transaction(func(tx *gorm.DB) error {
		for _, inst := range master {
			tunnel := buildTunnelFromInstance(endpointID, inst)
			if tunnel == nil {
				continue
			}

			var existing models.Tunnel
			err := tx.Where("endpoint_id = ? AND instance_id = ?", endpointID, inst.ID).First(&existing).Error
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				if cerr := tx.Create(tunnel).Error; cerr != nil {
					return fmt.Errorf("创建隧道 %s 失败: %v", inst.ID, cerr)
				}
				result.Created++
			case err != nil:
				return fmt.Errorf("查询隧道 %s 失败: %v", inst.ID, err)
			default:
				updates := nodepass.TunnelToMap(tunnel, inst.URL != "")
				if uerr := tx.Model(&models.Tunnel{}).Where("id = ?", existing.ID).Updates(updates).Error; uerr != nil {
					return fmt.Errorf("更新隧道 %s 失败: %v", inst.ID, uerr)
				}
				result.Updated++
			}
		}

		if !deleteMissing {
			result.Skipped = len(preview.Pull.Delete)
			if preview.Pull.DeleteBlocked {
				result.Warning = "主控返回 0 个实例；为避免误删，未删除任何面板记录。如需把面板实例恢复到主控，请选择“面板 → 主控”"
			} else if result.Skipped > 0 {
				result.Warning = fmt.Sprintf("已同步；%d 条面板独有记录未删除（删除需要确认）", result.Skipped)
			}
			return nil
		}

		for _, row := range panel {
			if row.InstanceID == nil || *row.InstanceID == "" {
				continue
			}
			if _, ok := masterIDs[*row.InstanceID]; ok {
				continue
			}
			if len(confirmed) > 0 {
				if _, ok := confirmed[*row.InstanceID]; !ok {
					// 预览之后才出现的面板记录不在用户确认范围内，保留。
					result.Skipped++
					continue
				}
			}
			if derr := tx.Where("tunnel_id = ?", row.ID).Delete(&models.TunnelOperationLog{}).Error; derr != nil {
				log.Warnf("[Sync] 删除隧道 %d 操作日志失败: %v", row.ID, derr)
			}
			if derr := tx.Delete(&models.Tunnel{}, row.ID).Error; derr != nil {
				return fmt.Errorf("删除面板独有隧道 %d 失败: %v", row.ID, derr)
			}
			result.Deleted++
			result.Results = append(result.Results, SyncApplyItem{
				TunnelID:   row.ID,
				InstanceID: *row.InstanceID,
				Name:       row.Name,
				Action:     "deleted",
			})
			log.Infof("[Sync] 端点 %d: 删除面板独有隧道 %d (实例 %s)", endpointID, row.ID, *row.InstanceID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	h.syncAfterApply(endpointID)
	return result, nil
}

// performPushSync 面板 → 主控：只为主控上不存在的记录创建实例。
// 通过 URL 归一化匹配实现幂等认领；不删除、不覆盖主控已有实例。
func (h *EndpointHandler) performPushSync(endpointID int64) (*SyncApplyResult, error) {
	panel, err := h.loadPanelTunnels(endpointID)
	if err != nil {
		return nil, err
	}
	master, err := nodepass.GetInstances(endpointID)
	if err != nil {
		return nil, fmt.Errorf("获取主控实例失败: %v", err)
	}
	master = usableMasterInstances(master)

	db := h.endpointService.DB()
	if db == nil {
		return nil, fmt.Errorf("数据库连接不可用")
	}
	preview := buildSyncPreview(endpointID, "", master, panel)
	result := &SyncApplyResult{Direction: "push"}

	rowByID := make(map[int64]models.Tunnel, len(panel))
	for _, row := range panel {
		rowByID[row.ID] = row
	}

	for _, item := range preview.Push.CannotPush {
		result.Skipped++
		result.Results = append(result.Results, SyncApplyItem{
			TunnelID:   item.TunnelID,
			InstanceID: item.InstanceID,
			Name:       item.Name,
			Action:     "skipped",
			Reason:     item.Note,
		})
	}

	for _, item := range preview.Push.Create {
		row, ok := rowByID[item.TunnelID]
		if !ok {
			continue
		}
		cmd := strings.TrimSpace(row.CommandLine)
		if cmd == "" {
			result.Skipped++
			result.Results = append(result.Results, SyncApplyItem{
				TunnelID: row.ID, Name: row.Name, Action: "skipped", Reason: "缺少配置行",
			})
			continue
		}

		instanceID := item.AdoptInstanceID
		action := "adopted"
		createdStatus := ""
		if instanceID == "" {
			created, cerr := nodepass.CreateInstance(endpointID, cmd)
			if cerr != nil {
				result.Failed++
				result.Results = append(result.Results, SyncApplyItem{
					TunnelID: row.ID, Name: row.Name, Action: "failed",
					Reason: "创建实例失败: " + cerr.Error(),
				})
				log.Warnf("[Sync] 端点 %d: 推送隧道 %d 创建实例失败: %v", endpointID, row.ID, cerr)
				continue
			}
			instanceID = created.ID
			createdStatus = created.Status
			action = "created"
			log.Infof("[Sync] 端点 %d: 推送隧道 %d 创建实例 %s", endpointID, row.ID, instanceID)
		} else {
			log.Infof("[Sync] 端点 %d: 推送隧道 %d 认领主控已有实例 %s", endpointID, row.ID, instanceID)
		}

		canonical, cerr := h.attachInstanceToTunnel(db, row, instanceID)
		if cerr != nil {
			result.Failed++
			result.Results = append(result.Results, SyncApplyItem{
				TunnelID: row.ID, InstanceID: instanceID, Name: row.Name, Action: "failed",
				Reason: "实例已创建，但更新面板记录失败: " + cerr.Error(),
			})
			log.Errorf("[Sync] 端点 %d: 隧道 %d 绑定实例 %s 失败: %v", endpointID, row.ID, instanceID, cerr)
			continue
		}

		// 旧实例 ID 已失效：先清掉 services 表对它的引用，再按 peer SID 重挂到新实例。
		if row.InstanceID != nil && *row.InstanceID != "" && *row.InstanceID != instanceID {
			if cerr := models.CleanupServicesForInstance(db, endpointID, *row.InstanceID); cerr != nil {
				log.Warnf("[Sync] 端点 %d: 清理旧实例 %s 的服务引用失败: %v", endpointID, *row.InstanceID, cerr)
			}
		}
		if createdStatus != "" {
			if uerr := db.Model(&models.Tunnel{}).Where("id = ?", canonical.ID).
				Update("status", models.TunnelStatus(createdStatus)).Error; uerr != nil {
				log.Warnf("[Sync] 端点 %d: 更新隧道 %d 状态失败: %v", endpointID, canonical.ID, uerr)
			}
		}

		note := h.applyInstanceMetadata(endpointID, canonical, instanceID)
		if action == "created" {
			result.Created++
		} else {
			result.Adopted++
		}
		result.Results = append(result.Results, SyncApplyItem{
			TunnelID:   canonical.ID,
			InstanceID: instanceID,
			Name:       canonical.Name,
			Action:     action,
			Reason:     note,
		})
	}

	if result.Created > 0 || result.Adopted > 0 {
		h.syncAfterApply(endpointID)
	}
	return result, nil
}

// attachInstanceToTunnel 把面板记录绑定到主控实例 ID。
// 优先原地更新 tunnels.instance_id，保留行 ID（分组、操作日志、排序都不受影响）。
// 如果主控的 create 事件已经被 SSE 先写入一条新记录，则合并两行，返回保留下来的行。
func (h *EndpointHandler) attachInstanceToTunnel(db *gorm.DB, row models.Tunnel, instanceID string) (models.Tunnel, error) {
	if row.InstanceID != nil && *row.InstanceID == instanceID {
		return row, nil
	}

	updateErr := db.Model(&models.Tunnel{}).Where("id = ?", row.ID).Updates(map[string]interface{}{
		"instance_id": instanceID,
		"updated_at":  time.Now(),
	}).Error
	if updateErr == nil {
		var updated models.Tunnel
		if err := db.First(&updated, row.ID).Error; err == nil {
			return updated, nil
		}
		row.InstanceID = &instanceID
		return row, nil
	}

	// 唯一索引 (endpoint_id, instance_id) 冲突：SSE create 事件已经先插入了新行。
	var existing models.Tunnel
	if err := db.Where("endpoint_id = ? AND instance_id = ?", row.EndpointID, instanceID).First(&existing).Error; err != nil {
		return models.Tunnel{}, updateErr
	}
	if existing.ID == row.ID {
		return existing, nil
	}
	return h.mergeTunnelRows(db, row, existing)
}

// mergeTunnelRows 把旧记录的配置/用户字段合并到 SSE 新建的记录上，然后删除旧记录。
func (h *EndpointHandler) mergeTunnelRows(db *gorm.DB, oldRow, newRow models.Tunnel) (models.Tunnel, error) {
	updates := map[string]interface{}{
		"updated_at": time.Now(),
	}
	if name := strings.TrimSpace(oldRow.Name); name != "" {
		updates["name"] = name
		newRow.Name = name
	}
	if oldRow.Sorts != 0 {
		updates["sorts"] = oldRow.Sorts
		newRow.Sorts = oldRow.Sorts
	}
	updates["enable_log_store"] = oldRow.EnableLogStore
	newRow.EnableLogStore = oldRow.EnableLogStore
	if cls := strings.TrimSpace(oldRow.CommandLine); cls != "" {
		updates["command_line"] = cls
		newRow.CommandLine = cls
	}
	if oldRow.Restart != nil {
		updates["restart"] = oldRow.Restart
		newRow.Restart = oldRow.Restart
	}
	// Update 走 map 时 GORM 不会自动调用序列化器，需要手动序列化 JSON 字段。
	if oldRow.Tags != nil {
		if tagsJSON, err := json.Marshal(oldRow.Tags); err == nil {
			updates["tags"] = string(tagsJSON)
			newRow.Tags = oldRow.Tags
		}
	}
	if oldRow.Peer != nil {
		if peerJSON, err := json.Marshal(oldRow.Peer); err == nil {
			updates["peer"] = string(peerJSON)
			newRow.Peer = oldRow.Peer
			if oldRow.Peer.SID != nil && *oldRow.Peer.SID != "" {
				updates["service_sid"] = *oldRow.Peer.SID
				newRow.ServiceSID = oldRow.Peer.SID
			}
		}
	}

	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.Tunnel{}).Where("id = ?", newRow.ID).Updates(updates).Error; err != nil {
			return err
		}
		// SSE 刚建的行通常没有分组；先清掉再迁移，避免重复关联。
		if err := tx.Where("tunnel_id = ?", newRow.ID).Delete(&models.TunnelGroup{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.TunnelGroup{}).Where("tunnel_id = ?", oldRow.ID).Update("tunnel_id", newRow.ID).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.TunnelOperationLog{}).Where("tunnel_id = ?", oldRow.ID).Update("tunnel_id", newRow.ID).Error; err != nil {
			return err
		}
		return tx.Delete(&models.Tunnel{}, oldRow.ID).Error
	})
	if err != nil {
		return models.Tunnel{}, err
	}
	return newRow, nil
}

// applyInstanceMetadata 把面板记录的别名/重启策略/标签/对端信息同步到主控实例。
// 这些失败不会影响实例已经创建成功，只作为提示返回。
func (h *EndpointHandler) applyInstanceMetadata(endpointID int64, row models.Tunnel, instanceID string) string {
	var notes []string

	if name := strings.TrimSpace(row.Name); name != "" {
		if _, err := nodepass.RenameInstance(endpointID, instanceID, name); err != nil {
			notes = append(notes, "设置名称失败: "+err.Error())
		}
	}
	if row.Restart != nil {
		if _, err := nodepass.SetRestartInstance(endpointID, instanceID, *row.Restart); err != nil {
			notes = append(notes, "设置 restart 失败: "+err.Error())
		}
	}
	if row.Tags != nil && len(*row.Tags) > 0 {
		if _, err := nodepass.UpdateInstanceTags(endpointID, instanceID, *row.Tags); err != nil {
			notes = append(notes, "设置标签失败: "+err.Error())
		}
	}
	if row.Peer != nil {
		if _, err := nodepass.UpdateInstancePeers(endpointID, instanceID, row.Peer); err != nil {
			notes = append(notes, "设置对端信息失败: "+err.Error())
		} else if row.Peer.SID != nil && *row.Peer.SID != "" &&
			row.Peer.Type != nil && *row.Peer.Type != "" {
			if err := models.RelinkServiceForInstance(
				h.endpointService.DB(),
				*row.Peer.SID,
				*row.Peer.Type,
				row.Type,
				endpointID,
				instanceID,
			); err != nil {
				notes = append(notes, "更新服务关联失败: "+err.Error())
			}
		}
	}

	return strings.Join(notes, "; ")
}
