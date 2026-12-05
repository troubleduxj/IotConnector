package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

const templateExportFormat = "factorybridge-template@1"

var (
	tplVarPattern      = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	modbusAddrRe       = regexp.MustCompile(`^([0134])(\d{4,5})$`)
	melsecDecAddrRe    = regexp.MustCompile(`^(?i)(ZR|[DMR])(\d{1,6})$`)
	melsecHexAddrRe    = regexp.MustCompile(`^(?i)([XYBW])([0-9A-F]{1,6})$`)
	finsAddrRe         = regexp.MustCompile(`^(?i)(DM|D|CIO|W|HR|H|AR)(\d{1,5})(\.\d{1,2})?$`)
	iec104AddrRe       = regexp.MustCompile(`^(?i)(IOA:)(\d+)$`)
	bacnetAddrRe       = regexp.MustCompile(`^(?i)(AI|AO|AV|BI|BO|BV|MI|MO|MV|MSI|MSO|MSV):(\d+)$`)
	defaultTplVarHints = map[string]string{
		"db":     "301",
		"prefix": "Line1",
	}
)

func (s *Server) customTemplatesSnapshot() []DeviceTemplate {
	items, ok := s.cfg().Raw["templates"].([]any)
	if !ok {
		return []DeviceTemplate{}
	}
	b, _ := json.Marshal(items)
	var result []DeviceTemplate
	if err := json.Unmarshal(b, &result); err != nil {
		return []DeviceTemplate{}
	}
	for i := range result {
		result[i].BuiltIn = false
		if result[i].Tags == nil {
			result[i].Tags = []DeviceTemplateTag{}
		}
	}
	return result
}

func (s *Server) allTemplatesSnapshot() []DeviceTemplate {
	builtIn := builtInDeviceTemplates()
	custom := s.customTemplatesSnapshot()
	all := make([]DeviceTemplate, 0, len(builtIn)+len(custom))
	all = append(all, builtIn...)
	all = append(all, custom...)
	return all
}

func (s *Server) saveCustomTemplatesLocked(items []DeviceTemplate) error {
	b, err := json.Marshal(items)
	if err != nil {
		return err
	}
	var raw []any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	return s.commitRawLocked("templates", raw)
}

func isBuiltInTemplateID(id string) bool {
	for _, tpl := range builtInDeviceTemplates() {
		if tpl.ID == id {
			return true
		}
	}
	return false
}

func cleanTemplateParams(params map[string]any) map[string]any {
	if len(params) == 0 {
		return map[string]any{}
	}
	redacted, _ := redactSecrets(params).(map[string]any)
	out := make(map[string]any, len(redacted))
	for k, v := range redacted {
		if isSecretKey(k) {
			continue
		}
		if strings.HasSuffix(k, "Set") && isSecretKey(strings.TrimSuffix(k, "Set")) {
			continue
		}
		out[k] = v
	}
	return out
}

func validateAndNormalizeTemplate(tpl *DeviceTemplate) error {
	tpl.Name = strings.TrimSpace(tpl.Name)
	tpl.Protocol = strings.TrimSpace(tpl.Protocol)
	tpl.Vendor = strings.TrimSpace(tpl.Vendor)
	tpl.Model = strings.TrimSpace(tpl.Model)
	tpl.Category = strings.TrimSpace(tpl.Category)
	tpl.Description = strings.TrimSpace(tpl.Description)
	if tpl.Name == "" || tpl.Protocol == "" {
		return fmt.Errorf("template name and protocol are required")
	}
	if tpl.DefaultPort < 1 || tpl.DefaultPort > 65535 {
		tpl.DefaultPort = 502
	}
	if tpl.PollIntervalMs < 50 {
		tpl.PollIntervalMs = 1000
	}
	if len(tpl.Tags) == 0 {
		return fmt.Errorf("template must include at least one tag")
	}
	if len(tpl.Tags) > maxBatchTagsCreate {
		return fmt.Errorf("template tag count exceeds limit (%d)", maxBatchTagsCreate)
	}
	seenKeys := make(map[string]bool, len(tpl.Tags))
	for i := range tpl.Tags {
		tag := &tpl.Tags[i]
		tag.Key = strings.TrimSpace(tag.Key)
		tag.Address = strings.TrimSpace(tag.Address)
		tag.DataType = strings.TrimSpace(tag.DataType)
		tag.Unit = strings.TrimSpace(tag.Unit)
		tag.Description = strings.TrimSpace(tag.Description)
		if tag.Key == "" || tag.Address == "" {
			return fmt.Errorf("tags[%d]: key and address are required", i)
		}
		lk := strings.ToLower(tag.Key)
		if seenKeys[lk] {
			return fmt.Errorf("duplicate tag key in template: %s", tag.Key)
		}
		seenKeys[lk] = true
		if tag.DataType == "" {
			tag.DataType = "Float"
		}
		if tag.Scale == 0 {
			tag.Scale = 1
		}
	}
	tpl.DefaultParams = cleanTemplateParams(tpl.DefaultParams)
	return nil
}

// listTemplates 返回全部设备点表模板（内置 + 自定义），支持按 protocol / category 筛选。
func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	protoFilter := strings.TrimSpace(r.URL.Query().Get("protocol"))
	catFilter := strings.TrimSpace(r.URL.Query().Get("category"))
	all := s.allTemplatesSnapshot()
	filtered := make([]DeviceTemplate, 0, len(all))
	for _, tpl := range all {
		if protoFilter != "" && !strings.EqualFold(tpl.Protocol, protoFilter) {
			continue
		}
		if catFilter != "" && !strings.EqualFold(tpl.Category, catFilter) {
			continue
		}
		filtered = append(filtered, tpl)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"templates": filtered,
	})
}

// createTemplate 创建或 JSON 导入自定义设备点表模板。
func (s *Server) createTemplate(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid template JSON"})
		return
	}
	// 兼容直接提交 DeviceTemplate 或提交导出的 { format: "factorybridge-template@1", template: {...} }
	var payload any = raw
	if inner, ok := raw["template"]; ok && inner != nil {
		payload = inner
	}
	encoded, _ := json.Marshal(payload)
	var tpl DeviceTemplate
	if err := json.Unmarshal(encoded, &tpl); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid template structure"})
		return
	}
	if err := validateAndNormalizeTemplate(&tpl); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	tpl.ID = newID("tpl_")
	tpl.BuiltIn = false
	tpl.UpdatedAt = time.Now().UnixMilli()

	s.configMu.Lock()
	custom := s.customTemplatesSnapshot()
	custom = append(custom, tpl)
	err := s.saveCustomTemplatesLocked(custom)
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "template.create", tpl.ID, map[string]any{"name": tpl.Name, "protocol": tpl.Protocol, "tags": len(tpl.Tags)})
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "template": tpl})
}

// updateTemplate 更新自定义设备点表模板（内置模板只读保护返回 403）。
func (s *Server) updateTemplate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("templateID"))
	if isBuiltInTemplateID(id) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "内置标准模板为只读，请克隆为自定义模板后再编辑"})
		return
	}
	var tpl DeviceTemplate
	if err := json.NewDecoder(r.Body).Decode(&tpl); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid template JSON"})
		return
	}
	if err := validateAndNormalizeTemplate(&tpl); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	tpl.ID = id
	tpl.BuiltIn = false
	tpl.UpdatedAt = time.Now().UnixMilli()

	s.configMu.Lock()
	custom := s.customTemplatesSnapshot()
	found := false
	for i := range custom {
		if custom[i].ID == id {
			custom[i] = tpl
			found = true
			break
		}
	}
	var err error
	if found {
		err = s.saveCustomTemplatesLocked(custom)
	}
	s.configMu.Unlock()
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "template not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "template.update", tpl.ID, map[string]any{"name": tpl.Name, "tags": len(tpl.Tags)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "template": tpl})
}

// deleteTemplate 删除自定义设备点表模板（内置模板只读保护返回 403）。
func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("templateID"))
	if isBuiltInTemplateID(id) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "内置标准模板不可删除"})
		return
	}
	s.configMu.Lock()
	custom := s.customTemplatesSnapshot()
	next := make([]DeviceTemplate, 0, len(custom))
	found := false
	for _, item := range custom {
		if item.ID == id {
			found = true
			continue
		}
		next = append(next, item)
	}
	var err error
	if found {
		err = s.saveCustomTemplatesLocked(next)
	}
	s.configMu.Unlock()
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "template not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "template.delete", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deletedId": id})
}

// createTemplateFromChannel 将已调通的通道及其全部位号一键逆向沉淀为自定义模板（自动去敏并剥离通道名前缀）。
func (s *Server) createTemplateFromChannel(w http.ResponseWriter, r *http.Request) {
	channelID := strings.TrimSpace(r.PathValue("channelID"))
	var body struct {
		Name        string `json:"name"`
		Vendor      string `json:"vendor"`
		Model       string `json:"model"`
		Category    string `json:"category"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	cfg := s.cfg()
	var ch *domain.Channel
	for i := range cfg.Channels {
		if cfg.Channels[i].ID == channelID {
			c := cfg.Channels[i]
			ch = &c
			break
		}
	}
	if ch == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "channel not found"})
		return
	}

	prefixWithDot := ch.Name + "."
	seenKeys := map[string]bool{}
	tplTags := make([]DeviceTemplateTag, 0)
	for _, t := range cfg.Tags {
		if t.ChannelID != channelID {
			continue
		}
		relKey := strings.TrimSpace(t.Name)
		if strings.HasPrefix(relKey, prefixWithDot) && len(relKey) > len(prefixWithDot) {
			relKey = strings.TrimSpace(relKey[len(prefixWithDot):])
		}
		if relKey == "" {
			relKey = t.Address
		}
		// 防重名键冲突
		baseKey := relKey
		seq := 2
		for seenKeys[strings.ToLower(relKey)] {
			relKey = fmt.Sprintf("%s_%d", baseKey, seq)
			seq++
		}
		seenKeys[strings.ToLower(relKey)] = true
		scale := t.Scale
		if scale == 0 {
			scale = 1
		}
		var engMin, engMax *float64
		if t.EngMin != nil {
			v := *t.EngMin
			engMin = &v
		}
		if t.EngMax != nil {
			v := *t.EngMax
			engMax = &v
		}
		tplTags = append(tplTags, DeviceTemplateTag{
			Key:         relKey,
			Address:     t.Address,
			DataType:    t.DataType,
			Unit:        t.Unit,
			Scale:       scale,
			Offset:      t.Offset,
			EngMin:      engMin,
			EngMax:      engMax,
			Description: t.Description,
		})
	}
	if len(tplTags) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "通道暂无可提取的位号，请先添加位号后再保存为模板"})
		return
	}

	tplName := strings.TrimSpace(body.Name)
	if tplName == "" {
		tplName = ch.Name + " 模板"
	}
	category := strings.TrimSpace(body.Category)
	if category == "" {
		category = "自定义"
	}
	tpl := DeviceTemplate{
		ID:             newID("tpl_"),
		Name:           tplName,
		Vendor:         strings.TrimSpace(body.Vendor),
		Model:          strings.TrimSpace(body.Model),
		Category:       category,
		Protocol:       ch.Protocol,
		DefaultPort:    ch.Port,
		PollIntervalMs: ch.PollIntervalMs,
		DefaultParams:  cleanTemplateParams(ch.Params),
		Tags:           tplTags,
		Description:    strings.TrimSpace(body.Description),
		BuiltIn:        false,
		UpdatedAt:      time.Now().UnixMilli(),
	}
	// OPC UA 的 endpointUrl 属于单台设备地址，提取为模板时去掉避免误连原机器
	if ch.Protocol == acquisition.ProtocolOPCUA {
		delete(tpl.DefaultParams, "endpointUrl")
	}
	if err := validateAndNormalizeTemplate(&tpl); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	s.configMu.Lock()
	custom := s.customTemplatesSnapshot()
	custom = append(custom, tpl)
	err := s.saveCustomTemplatesLocked(custom)
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "template.from_channel", tpl.ID, map[string]any{
		"sourceChannelId": channelID,
		"name":            tpl.Name,
		"tags":            len(tpl.Tags),
	})
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "template": tpl})
}

func extractTemplateVars(tags []DeviceTemplateTag) []string {
	seen := map[string]bool{}
	for _, t := range tags {
		for _, m := range tplVarPattern.FindAllStringSubmatch(t.Address, -1) {
			if len(m) >= 2 {
				seen[m[1]] = true
			}
		}
	}
	vars := make([]string, 0, len(seen))
	for k := range seen {
		vars = append(vars, k)
	}
	sort.Strings(vars)
	return vars
}

func instantiateTemplateAddress(protocol, rawAddr string, vars map[string]string, offset int) (string, error) {
	resolved := tplVarPattern.ReplaceAllStringFunc(rawAddr, func(match string) string {
		sub := tplVarPattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		name := sub[1]
		if vars != nil {
			if v, ok := vars[name]; ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		if def, ok := defaultTplVarHints[strings.ToLower(name)]; ok {
			return def
		}
		return match
	})
	if tplVarPattern.MatchString(resolved) {
		return "", fmt.Errorf("模板地址 %q 存在未填充的占位符变量", rawAddr)
	}
	if offset == 0 {
		return resolved, nil
	}
	return shiftTagAddress(protocol, resolved, offset)
}

func shiftTagAddress(protocol, addr string, offset int) (string, error) {
	if offset == 0 {
		return addr, nil
	}
	trimmed := strings.TrimSpace(addr)
	switch protocol {
	case "Modbus TCP":
		m := modbusAddrRe.FindStringSubmatch(trimmed)
		if m == nil {
			return trimmed, nil
		}
		bank := m[1]
		digits := m[2]
		idx, err := strconv.Atoi(digits)
		if err != nil {
			return trimmed, nil
		}
		next := idx + offset
		maxIdx := 9999
		if len(digits) == 5 {
			maxIdx = 65535
		}
		if next < 1 || next > maxIdx {
			return "", fmt.Errorf("Modbus 地址 %s 偏移 %d 后越界 (%d)", trimmed, offset, next)
		}
		return fmt.Sprintf("%s%0*d", bank, len(digits), next), nil

	case "Mitsubishi MELSEC":
		if m := melsecDecAddrRe.FindStringSubmatch(trimmed); m != nil {
			idx, _ := strconv.Atoi(m[2])
			next := idx + offset
			if next < 0 {
				return "", fmt.Errorf("MELSEC 地址 %s 偏移 %d 后为负数", trimmed, offset)
			}
			return fmt.Sprintf("%s%d", strings.ToUpper(m[1]), next), nil
		}
		if m := melsecHexAddrRe.FindStringSubmatch(trimmed); m != nil {
			idx, err := strconv.ParseInt(m[2], 16, 64)
			if err == nil {
				next := idx + int64(offset)
				if next < 0 {
					return "", fmt.Errorf("MELSEC 十六进制地址 %s 偏移 %d 后为负数", trimmed, offset)
				}
				return fmt.Sprintf("%s%X", strings.ToUpper(m[1]), next), nil
			}
		}
		return trimmed, nil

	case "Omron FINS":
		if m := finsAddrRe.FindStringSubmatch(trimmed); m != nil {
			idx, _ := strconv.Atoi(m[2])
			next := idx + offset
			if next < 0 {
				return "", fmt.Errorf("FINS 地址 %s 偏移 %d 后为负数", trimmed, offset)
			}
			return fmt.Sprintf("%s%d%s", strings.ToUpper(m[1]), next, m[3]), nil
		}
		return trimmed, nil

	case "IEC 60870-5-104":
		if m := iec104AddrRe.FindStringSubmatch(trimmed); m != nil {
			idx, _ := strconv.Atoi(m[2])
			next := idx + offset
			if next < 0 {
				return "", fmt.Errorf("IEC104 地址 %s 偏移 %d 后为负数", trimmed, offset)
			}
			return fmt.Sprintf("IOA:%d", next), nil
		}
		return trimmed, nil

	case "BACnet/IP":
		if m := bacnetAddrRe.FindStringSubmatch(trimmed); m != nil {
			idx, _ := strconv.Atoi(m[2])
			next := idx + offset
			if next < 0 {
				return "", fmt.Errorf("BACnet 地址 %s 偏移 %d 后为负数", trimmed, offset)
			}
			return fmt.Sprintf("%s:%d", strings.ToUpper(m[1]), next), nil
		}
		return trimmed, nil

	default:
		return trimmed, nil
	}
}

// applyTemplate 按变量与地址偏移实例化设备点表模板：支持 create_channel（一键建通道+全点表）或 append_tags（向已有通道追加点表）。
func (s *Server) applyTemplate(w http.ResponseWriter, r *http.Request) {
	templateID := strings.TrimSpace(r.PathValue("templateID"))
	var targetTpl *DeviceTemplate
	for _, item := range s.allTemplatesSnapshot() {
		if item.ID == templateID {
			c := cloneTemplate(item)
			targetTpl = &c
			break
		}
	}
	if targetTpl == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "template not found"})
		return
	}

	var body struct {
		Mode           string            `json:"mode"` // create_channel | append_tags
		ChannelID      string            `json:"channelId"`
		ChannelName    string            `json:"channelName"`
		Host           string            `json:"host"`
		Port           int               `json:"port"`
		PollIntervalMs int               `json:"pollIntervalMs"`
		Enabled        *bool             `json:"enabled"`
		Params         map[string]any    `json:"params"`
		TagPrefix      string            `json:"tagPrefix"`
		Vars           map[string]string `json:"vars"`
		AddressOffset  int               `json:"addressOffset"`
		SkipDuplicates *bool             `json:"skipDuplicates"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid apply JSON"})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(body.Mode))
	if mode == "" {
		if strings.TrimSpace(body.ChannelID) != "" {
			mode = "append_tags"
		} else {
			mode = "create_channel"
		}
	}
	if mode != "create_channel" && mode != "append_tags" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "mode must be create_channel or append_tags"})
		return
	}

	skipDup := true
	if body.SkipDuplicates != nil {
		skipDup = *body.SkipDuplicates
	}

	buildTags := func(channelID, prefix string) ([]domain.Tag, error) {
		prefix = strings.TrimSpace(prefix)
		out := make([]domain.Tag, 0, len(targetTpl.Tags))
		for _, item := range targetTpl.Tags {
			addr, err := instantiateTemplateAddress(targetTpl.Protocol, item.Address, body.Vars, body.AddressOffset)
			if err != nil {
				return nil, err
			}
			tagName := item.Key
			if prefix != "" {
				tagName = prefix + "." + item.Key
			}
			var engMin, engMax *float64
			if item.EngMin != nil {
				v := *item.EngMin
				engMin = &v
			}
			if item.EngMax != nil {
				v := *item.EngMax
				engMax = &v
			}
			scale := item.Scale
			if scale == 0 {
				scale = 1
			}
			out = append(out, domain.Tag{
				ID:          newID("tag-"),
				ChannelID:   channelID,
				Name:        tagName,
				Address:     addr,
				DataType:    item.DataType,
				Unit:        item.Unit,
				Scale:       scale,
				Offset:      item.Offset,
				EngMin:      engMin,
				EngMax:      engMax,
				Description: item.Description,
			})
		}
		return out, nil
	}

	if mode == "create_channel" {
		chName := strings.TrimSpace(body.ChannelName)
		host := strings.TrimSpace(body.Host)
		port := body.Port
		if port <= 0 {
			port = targetTpl.DefaultPort
		}
		if chName == "" || host == "" || port < 1 || port > 65535 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channelName, host and valid port (1..65535) are required"})
			return
		}
		pollMs := body.PollIntervalMs
		if pollMs < 50 {
			pollMs = targetTpl.PollIntervalMs
		}
		if pollMs < 50 {
			pollMs = 1000
		}
		enabled := true
		if body.Enabled != nil {
			enabled = *body.Enabled
		}
		mergedParams := make(map[string]any, len(targetTpl.DefaultParams)+len(body.Params)+1)
		for k, v := range targetTpl.DefaultParams {
			mergedParams[k] = v
		}
		for k, v := range body.Params {
			mergedParams[k] = v
		}
		if targetTpl.Protocol == acquisition.ProtocolOPCUA {
			if ep, _ := mergedParams["endpointUrl"].(string); strings.TrimSpace(ep) == "" {
				mergedParams["endpointUrl"] = fmt.Sprintf("opc.tcp://%s:%d", host, port)
			}
		}
		if status, msg := validateRDBChannelWritePolicy(r, targetTpl.Protocol, nil, mergedParams); status != 0 {
			writeJSON(w, status, map[string]any{"ok": false, "error": msg})
			return
		}
		if status, msg := validateHTTPChannelWritePolicy(r, targetTpl.Protocol, nil, mergedParams); status != 0 {
			writeJSON(w, status, map[string]any{"ok": false, "error": msg})
			return
		}

		chID := newID("channel-")
		prefix := strings.TrimSpace(body.TagPrefix)
		if prefix == "" {
			prefix = chName
		}
		tagsToCreate, err := buildTags(chID, prefix)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		newChannel := domain.Channel{
			ID:             chID,
			Name:           chName,
			Protocol:       targetTpl.Protocol,
			Host:           host,
			Port:           port,
			Enabled:        enabled,
			PollIntervalMs: pollMs,
			Params:         mergedParams,
		}

		s.configMu.Lock()
		dupName := false
		persistErr := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
			for _, existing := range cfg.Channels {
				if strings.EqualFold(existing.Name, chName) {
					dupName = true
					return false
				}
			}
			cfg.Channels = append(cfg.Channels, newChannel)
			cfg.Tags = append(cfg.Tags, tagsToCreate...)
			return true
		})
		s.configMu.Unlock()
		if dupName {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "通道名已存在: " + chName})
			return
		}
		if persistErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": persistErr.Error()})
			return
		}
		s.recordAudit(r, actor(r), "template.apply", chID, map[string]any{
			"templateId": templateID,
			"mode":       mode,
			"created":    len(tagsToCreate),
		})
		writeJSON(w, http.StatusCreated, map[string]any{
			"ok":               true,
			"mode":             mode,
			"channel":          redactChannel(newChannel),
			"createdCount":     len(tagsToCreate),
			"skipped":          0,
			"skippedAddresses": []string{},
			"tags":             tagsToCreate,
		})
		return
	}

	// mode == "append_tags"
	channelID := strings.TrimSpace(body.ChannelID)
	if channelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channelId is required for append_tags mode"})
		return
	}
	s.configMu.Lock()
	var targetCh *domain.Channel
	for i := range s.cfg().Channels {
		if s.cfg().Channels[i].ID == channelID {
			c := s.cfg().Channels[i]
			targetCh = &c
			break
		}
	}
	if targetCh == nil {
		s.configMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "channel not found"})
		return
	}
	if !strings.EqualFold(targetCh.Protocol, targetTpl.Protocol) {
		s.configMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("模板协议 (%s) 与目标通道协议 (%s) 不一致", targetTpl.Protocol, targetCh.Protocol),
		})
		return
	}
	prefix := strings.TrimSpace(body.TagPrefix)
	if prefix == "" {
		prefix = targetCh.Name
	}
	candidates, err := buildTags(channelID, prefix)
	if err != nil {
		s.configMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	created := make([]domain.Tag, 0, len(candidates))
	skippedAddrs := make([]string, 0)
	persistErr := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		existingAddr := make(map[string]bool, len(cfg.Tags))
		if skipDup {
			for _, t := range cfg.Tags {
				if t.ChannelID == channelID {
					existingAddr[strings.TrimSpace(t.Address)] = true
				}
			}
		}
		for _, tag := range candidates {
			if skipDup && existingAddr[tag.Address] {
				skippedAddrs = append(skippedAddrs, tag.Address)
				continue
			}
			existingAddr[tag.Address] = true
			cfg.Tags = append(cfg.Tags, tag)
			created = append(created, tag)
		}
		return len(created) > 0
	})
	s.configMu.Unlock()
	if persistErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": persistErr.Error()})
		return
	}
	if len(created) > 0 {
		s.recordAudit(r, actor(r), "template.apply", channelID, map[string]any{
			"templateId": templateID,
			"mode":       mode,
			"created":    len(created),
			"skipped":    len(skippedAddrs),
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":               true,
		"mode":             mode,
		"channel":          redactChannel(*targetCh),
		"createdCount":     len(created),
		"skipped":          len(skippedAddrs),
		"skippedAddresses": skippedAddrs,
		"tags":             created,
	})
}
