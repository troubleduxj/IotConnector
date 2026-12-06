package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func (s *Server) tags(w http.ResponseWriter, r *http.Request) {
	tags := s.cfg().Tags
	if tags == nil {
		tags = []domain.Tag{}
	}
	writeJSON(w, http.StatusOK, tags)
}

func (s *Server) createTag(w http.ResponseWriter, r *http.Request) {
	var tag domain.Tag
	if err := json.NewDecoder(r.Body).Decode(&tag); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid tag JSON"})
		return
	}
	tag.ID = newID("tag-")
	if tag.ChannelID == "" || tag.Name == "" || tag.Address == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "channelId, name and address are required"})
		return
	}
	s.configMu.Lock()
	foundChannel := false
	err := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		for _, channel := range cfg.Channels {
			if channel.ID == tag.ChannelID {
				foundChannel = true
				break
			}
		}
		if foundChannel {
			cfg.Tags = append(cfg.Tags, tag)
			return true
		}
		return false
	})
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !foundChannel {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "channel not found"})
		return
	}
	s.recordAudit(r, actor(r), "tag.create", tag.ID, map[string]any{"name": tag.Name, "channelId": tag.ChannelID, "address": tag.Address})
	writeJSON(w, http.StatusCreated, tag)
}

const maxBatchTagsCreate = 1000

// createTagsBatch 原子批量创建位号：单次写盘、单次版本快照、单次采集引擎重载，可选按地址去重。
func (s *Server) createTagsBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ChannelID      string       `json:"channelId"`
		SkipDuplicates *bool        `json:"skipDuplicates"`
		Tags           []domain.Tag `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid batch tags JSON"})
		return
	}
	if len(body.Tags) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "tags array must not be empty"})
		return
	}
	if len(body.Tags) > maxBatchTagsCreate {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("batch size exceeds limit (%d)", maxBatchTagsCreate)})
		return
	}
	skipDup := true
	if body.SkipDuplicates != nil {
		skipDup = *body.SkipDuplicates
	}
	defaultChannelID := strings.TrimSpace(body.ChannelID)

	normalized := make([]domain.Tag, 0, len(body.Tags))
	for i, tag := range body.Tags {
		if strings.TrimSpace(tag.ChannelID) == "" {
			tag.ChannelID = defaultChannelID
		}
		tag.ChannelID = strings.TrimSpace(tag.ChannelID)
		tag.Name = strings.TrimSpace(tag.Name)
		tag.Address = strings.TrimSpace(tag.Address)
		if tag.ChannelID == "" || tag.Name == "" || tag.Address == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("tag[%d]: channelId, name and address are required", i),
			})
			return
		}
		if strings.TrimSpace(tag.DataType) == "" {
			tag.DataType = "Float"
		}
		if tag.Scale == 0 {
			tag.Scale = 1
		}
		normalized = append(normalized, tag)
	}

	s.configMu.Lock()
	var missingChannel string
	created := make([]domain.Tag, 0, len(normalized))
	skippedAddrs := make([]string, 0)
	err := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		channelSet := make(map[string]bool, len(cfg.Channels))
		for _, ch := range cfg.Channels {
			channelSet[ch.ID] = true
		}
		for _, tag := range normalized {
			if !channelSet[tag.ChannelID] {
				missingChannel = tag.ChannelID
				return false
			}
		}
		existingKey := make(map[string]bool, len(cfg.Tags))
		if skipDup {
			for _, t := range cfg.Tags {
				existingKey[t.ChannelID+"\x00"+strings.TrimSpace(t.Address)] = true
			}
		}
		for _, tag := range normalized {
			key := tag.ChannelID + "\x00" + tag.Address
			if skipDup && existingKey[key] {
				skippedAddrs = append(skippedAddrs, tag.Address)
				continue
			}
			tag.ID = newID("tag-")
			existingKey[key] = true
			cfg.Tags = append(cfg.Tags, tag)
			created = append(created, tag)
		}
		return len(created) > 0
	})
	s.configMu.Unlock()

	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if missingChannel != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel not found: " + missingChannel})
		return
	}
	if len(created) > 0 {
		auditTarget := defaultChannelID
		if auditTarget == "" {
			auditTarget = created[0].ChannelID
		}
		s.recordAudit(r, actor(r), "tag.batch_create", auditTarget, map[string]any{
			"created": len(created),
			"skipped": len(skippedAddrs),
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":               true,
		"created":          created,
		"createdCount":     len(created),
		"skipped":          len(skippedAddrs),
		"skippedAddresses": skippedAddrs,
	})
}

var allowedBatchTagPatchKeys = map[string]bool{
	"dataType":    true,
	"unit":        true,
	"scale":       true,
	"offset":      true,
	"engMin":      true,
	"engMax":      true,
	"description": true,
}

// updateTagsBatch 原子批量更新指定位号集合的公共属性（仅覆盖 patch 中显式提供的安全字段）。
func (s *Server) updateTagsBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TagIDs []string       `json:"tagIds"`
		Patch  map[string]any `json:"patch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid batch update JSON"})
		return
	}
	if len(body.TagIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "tagIds must not be empty"})
		return
	}
	if len(body.TagIDs) > maxBatchTagsCreate {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("batch size exceeds limit (%d)", maxBatchTagsCreate)})
		return
	}
	sanitizedPatch := make(map[string]any, len(body.Patch))
	for k, v := range body.Patch {
		if !allowedBatchTagPatchKeys[k] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "unsupported batch patch field: " + k})
			return
		}
		sanitizedPatch[k] = v
	}
	if len(sanitizedPatch) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "patch must specify at least one field"})
		return
	}
	if dt, ok := sanitizedPatch["dataType"]; ok {
		sVal, _ := dt.(string)
		if strings.TrimSpace(sVal) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "dataType cannot be empty"})
			return
		}
	}
	encodedPatch, err := json.Marshal(sanitizedPatch)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid patch payload"})
		return
	}

	targetSet := make(map[string]bool, len(body.TagIDs))
	uniqueIDs := make([]string, 0, len(body.TagIDs))
	for _, rawID := range body.TagIDs {
		id := strings.TrimSpace(rawID)
		if id != "" && !targetSet[id] {
			targetSet[id] = true
			uniqueIDs = append(uniqueIDs, id)
		}
	}
	if len(uniqueIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "tagIds must not be empty"})
		return
	}

	s.configMu.Lock()
	matchedSet := make(map[string]bool, len(uniqueIDs))
	updatedCount := 0
	var invalidErr string
	persistErr := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		changed := false
		for i := range cfg.Tags {
			if !targetSet[cfg.Tags[i].ID] {
				continue
			}
			candidate := cfg.Tags[i]
			if cfg.Tags[i].EngMin != nil {
				v := *cfg.Tags[i].EngMin
				candidate.EngMin = &v
			}
			if cfg.Tags[i].EngMax != nil {
				v := *cfg.Tags[i].EngMax
				candidate.EngMax = &v
			}
			if _, clearMin := sanitizedPatch["engMin"]; clearMin && sanitizedPatch["engMin"] == nil {
				candidate.EngMin = nil
			}
			if _, clearMax := sanitizedPatch["engMax"]; clearMax && sanitizedPatch["engMax"] == nil {
				candidate.EngMax = nil
			}
			if uerr := json.Unmarshal(encodedPatch, &candidate); uerr != nil {
				invalidErr = uerr.Error()
				return false
			}
			candidate.ID = cfg.Tags[i].ID
			candidate.ChannelID = cfg.Tags[i].ChannelID
			candidate.Name = cfg.Tags[i].Name
			candidate.Address = cfg.Tags[i].Address
			cfg.Tags[i] = candidate
			matchedSet[candidate.ID] = true
			updatedCount++
			changed = true
		}
		return changed
	})
	s.configMu.Unlock()

	if invalidErr != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid patch value: " + invalidErr})
		return
	}
	if persistErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": persistErr.Error()})
		return
	}
	missingIDs := make([]string, 0)
	for _, id := range uniqueIDs {
		if !matchedSet[id] {
			missingIDs = append(missingIDs, id)
		}
	}
	if updatedCount > 0 {
		fields := make([]string, 0, len(sanitizedPatch))
		for k := range sanitizedPatch {
			fields = append(fields, k)
		}
		s.recordAudit(r, actor(r), "tag.batch_update", fmt.Sprintf("%d tags", updatedCount), map[string]any{
			"updated": updatedCount,
			"fields":  fields,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"updatedCount": updatedCount,
		"missingIds":   missingIDs,
	})
}

// deleteTagsBatch 原子批量删除位号：单次写盘、单次版本快照、单次采集引擎重载。
func (s *Server) deleteTagsBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TagIDs []string `json:"tagIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid batch delete JSON"})
		return
	}
	if len(body.TagIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "tagIds must not be empty"})
		return
	}
	if len(body.TagIDs) > maxBatchTagsCreate {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("batch size exceeds limit (%d)", maxBatchTagsCreate)})
		return
	}
	targetSet := make(map[string]bool, len(body.TagIDs))
	uniqueIDs := make([]string, 0, len(body.TagIDs))
	for _, rawID := range body.TagIDs {
		id := strings.TrimSpace(rawID)
		if id != "" && !targetSet[id] {
			targetSet[id] = true
			uniqueIDs = append(uniqueIDs, id)
		}
	}
	if len(uniqueIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "tagIds must not be empty"})
		return
	}

	s.configMu.Lock()
	deletedSet := make(map[string]bool, len(uniqueIDs))
	deletedCount := 0
	persistErr := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		remaining := make([]domain.Tag, 0, len(cfg.Tags))
		for _, tag := range cfg.Tags {
			if targetSet[tag.ID] {
				deletedSet[tag.ID] = true
				deletedCount++
				continue
			}
			remaining = append(remaining, tag)
		}
		if deletedCount == 0 {
			return false
		}
		cfg.Tags = remaining
		return true
	})
	s.configMu.Unlock()

	if persistErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": persistErr.Error()})
		return
	}
	missingIDs := make([]string, 0)
	for _, id := range uniqueIDs {
		if !deletedSet[id] {
			missingIDs = append(missingIDs, id)
		}
	}
	if deletedCount > 0 {
		s.recordAudit(r, actor(r), "tag.batch_delete", fmt.Sprintf("%d tags", deletedCount), map[string]any{
			"deleted": deletedCount,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"deletedCount": deletedCount,
		"missingIds":   missingIDs,
	})
}

func (s *Server) updateTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("tagID")
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid tag JSON"})
		return
	}
	// 标签 ID 不可修改；移动标签到其他通道不支持，忽略 "channelId"。
	delete(patch, "id")
	delete(patch, "channelId")
	s.configMu.Lock()
	var result domain.Tag
	found := false
	invalid := false
	err := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		for i := range cfg.Tags {
			if cfg.Tags[i].ID == id {
				found = true
				candidate := cfg.Tags[i]
				if cfg.Tags[i].EngMin != nil {
					v := *cfg.Tags[i].EngMin
					candidate.EngMin = &v
				}
				if cfg.Tags[i].EngMax != nil {
					v := *cfg.Tags[i].EngMax
					candidate.EngMax = &v
				}
				encoded, _ := json.Marshal(patch)
				if err := json.Unmarshal(encoded, &candidate); err != nil {
					invalid = true
					return false
				}
				candidate.ID = id
				candidate.ChannelID = cfg.Tags[i].ChannelID
				if candidate.Name == "" || candidate.Address == "" {
					invalid = true
					return false
				}
				cfg.Tags[i] = candidate
				result = candidate
				return true
			}
		}
		return false
	})
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "tag not found"})
		return
	}
	if invalid {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name and address are required"})
		return
	}
	s.recordAudit(r, actor(r), "tag.update", result.ID, map[string]any{"name": result.Name, "address": result.Address})
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) deleteTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("tagID")
	s.configMu.Lock()
	found := false
	err := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		for i := range cfg.Tags {
			if cfg.Tags[i].ID == id {
				cfg.Tags = append(cfg.Tags[:i], cfg.Tags[i+1:]...)
				found = true
				return true
			}
		}
		return false
	})
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "tag not found"})
		return
	}
	s.recordAudit(r, actor(r), "tag.delete", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) liveTags(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, wireSamples(s.engine.Snapshot()))
}

// ValidateTagWriteBounds enforces configured engMin/engMax engineering limits on numeric writes.
func (s *Server) ValidateTagWriteBounds(tagID string, value acquisition.Value) error {
	if value.Number == nil {
		return nil
	}
	num := *value.Number
	if math.IsNaN(num) || math.IsInf(num, 0) {
		return fmt.Errorf("write value must be a finite number")
	}
	for _, tag := range s.cfg().Tags {
		if tag.ID == tagID {
			if tag.EngMin != nil && num < *tag.EngMin {
				return fmt.Errorf("value %v is below tag %q engMin (%v)", num, tag.Name, *tag.EngMin)
			}
			if tag.EngMax != nil && num > *tag.EngMax {
				return fmt.Errorf("value %v exceeds tag %q engMax (%v)", num, tag.Name, *tag.EngMax)
			}
			return nil
		}
	}
	return nil
}

func (s *Server) writeTag(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Value json.RawMessage `json:"value"`
	}
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON body"})
		return
	}
	value, err := decodeWriteValue(request.Value)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	tagID := r.PathValue("tagID")
	if boundsErr := s.ValidateTagWriteBounds(tagID, value); boundsErr != nil {
		s.recordWrite(r, tagID, value, boundsErr)
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": boundsErr.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.engine.Write(ctx, tagID, value); err != nil {
		s.recordWrite(r, tagID, value, err)
		status := http.StatusBadGateway
		if strings.Contains(strings.ToLower(err.Error()), "unknown tag") {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordWrite(r, tagID, value, nil)
	s.shadowStore.SetDesired(tagID, wireValue(value), actor(r))
	s.scheduleShadowPublish()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func decodeWriteValue(raw json.RawMessage) (acquisition.Value, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return acquisition.Value{}, fmt.Errorf("body.value required")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return acquisition.Value{}, fmt.Errorf("invalid body.value")
	}
	switch value := value.(type) {
	case json.Number:
		number, err := value.Float64()
		if err != nil {
			return acquisition.Value{}, fmt.Errorf("body.value must be a finite number")
		}
		return acquisition.NumberValue(number), nil
	case bool:
		return acquisition.BoolValue(value), nil
	case string:
		return acquisition.StringValue(value), nil
	default:
		return acquisition.Value{}, fmt.Errorf("body.value must be a number, string, or boolean")
	}
}
