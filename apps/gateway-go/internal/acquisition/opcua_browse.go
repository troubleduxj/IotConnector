package acquisition

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
)

// OPCUAEndpointInfo 描述通过 GetEndpoints 发现的服务端端点安全与认证能力。
type OPCUAEndpointInfo struct {
	EndpointURL      string   `json:"endpointUrl"`
	SecurityMode     string   `json:"securityMode"`
	SecurityPolicy   string   `json:"securityPolicy"`
	SecurityLevel    uint8    `json:"securityLevel"`
	UserTokenTypes   []string `json:"userTokenTypes"`
	ServerName       string   `json:"serverName,omitempty"`
	ServerProductURI string   `json:"serverProductUri,omitempty"`
}

// OPCUABrowseRequest 定义单层节点树懒加载浏览请求。
type OPCUABrowseRequest struct {
	NodeID        string `json:"nodeId"`
	MaxNodes      int    `json:"maxNodes"`
	IncludeValues bool   `json:"includeValues"`
	Filter        string `json:"filter"`
}

// OPCUABrowsedNode 描述地址空间中单个子节点的元信息与可选实时采样值。
type OPCUABrowsedNode struct {
	NodeID            string `json:"nodeId"`
	BrowseName        string `json:"browseName"`
	DisplayName       string `json:"displayName"`
	NodeClass         string `json:"nodeClass"`
	HasChildren       bool   `json:"hasChildren"`
	DataTypeName      string `json:"dataTypeName,omitempty"`
	SuggestedDataType string `json:"suggestedDataType,omitempty"`
	Writable          bool   `json:"writable"`
	Description       string `json:"description,omitempty"`
	SampleValue       any    `json:"sampleValue,omitempty"`
	StatusCode        string `json:"statusCode,omitempty"`
}

// OPCUABrowseResult 节点树单层浏览结果。
type OPCUABrowseResult struct {
	ParentNodeID  string             `json:"parentNodeId"`
	TotalReturned int                `json:"totalReturned"`
	Truncated     bool               `json:"truncated"`
	Nodes         []OPCUABrowsedNode `json:"nodes"`
}

// DiscoverOPCUAEndpoints 调用 GetEndpoints 发现目标 OPC UA 服务器支持的全部安全模式、策略及认证方式。
func DiscoverOPCUAEndpoints(ctx context.Context, ch Channel) ([]OPCUAEndpointInfo, error) {
	cfg := parseOPCUAConfig(ch)
	endpointURL := cfg.EndpointURL
	if endpointURL == "" {
		return nil, fmt.Errorf("endpointUrl 不能为空")
	}
	started := time.Now()
	if ch.ID != "" {
		recordFrameWithNote(ch.ID, "TX", []byte("GET_ENDPOINTS "+endpointURL), "OPCUA DISCOVERY")
	}
	endpoints, err := opcua.GetEndpoints(ctx, endpointURL)
	if err != nil {
		if ch.ID != "" {
			recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA DISCOVERY ERR")
		}
		return nil, fmt.Errorf("OPC UA 发现端点失败 (%s): %w", endpointURL, err)
	}
	out := make([]OPCUAEndpointInfo, 0, len(endpoints))
	for _, ep := range endpoints {
		if ep == nil {
			continue
		}
		info := OPCUAEndpointInfo{
			EndpointURL:    ep.EndpointURL,
			SecurityMode:   opcuaSecurityModeLabel(ep.SecurityMode),
			SecurityPolicy: opcuaPolicyShortName(ep.SecurityPolicyURI),
			SecurityLevel:  ep.SecurityLevel,
			UserTokenTypes: opcuaEndpointAuthLabels(ep),
		}
		if ep.Server != nil {
			if ep.Server.ApplicationName != nil {
				info.ServerName = ep.Server.ApplicationName.Text
			}
			info.ServerProductURI = ep.Server.ProductURI
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SecurityLevel != out[j].SecurityLevel {
			return out[i].SecurityLevel > out[j].SecurityLevel
		}
		if out[i].SecurityMode != out[j].SecurityMode {
			return out[i].SecurityMode < out[j].SecurityMode
		}
		return out[i].SecurityPolicy < out[j].SecurityPolicy
	})
	if ch.ID != "" {
		summary := fmt.Sprintf("GET_ENDPOINTS OK %d endpoints (%dms)", len(out), time.Since(started).Milliseconds())
		recordFrameWithNote(ch.ID, "RX", []byte(summary), "OPCUA DISCOVERY")
	}
	return out, nil
}

// BrowseOPCUANodes 从指定父节点（默认 i=85 ObjectsFolder）执行两步低 RTT 懒加载浏览：
// 1. Browse + BrowseNext（达上限自动释放 ContinuationPoint）；
// 2. 将所有 Variable 子节点的 DataType / AccessLevel / Description / Value 合并进批量 ReadRequest。
func BrowseOPCUANodes(ctx context.Context, ch Channel, req OPCUABrowseRequest) (*OPCUABrowseResult, error) {
	parentStr := strings.TrimSpace(req.NodeID)
	if parentStr == "" {
		parentStr = "i=85" // ObjectsFolder
	}
	parentID, err := ua.ParseNodeID(parentStr)
	if err != nil {
		return nil, fmt.Errorf("无效的 OPC UA NodeId (%s): %w", parentStr, err)
	}
	maxNodes := req.MaxNodes
	if maxNodes <= 0 {
		maxNodes = 200
	}
	if maxNodes > 500 {
		maxNodes = 500
	}
	filterLower := strings.ToLower(strings.TrimSpace(req.Filter))

	started := time.Now()
	client, err := dialOPCUAClient(ctx, ch)
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = client.Close(closeCtx)
	}()

	if ch.ID != "" {
		txNote := fmt.Sprintf("BROWSE parent=%s max=%d values=%v", parentID.String(), maxNodes, req.IncludeValues)
		if filterLower != "" {
			txNote += " filter=" + req.Filter
		}
		recordFrameWithNote(ch.ID, "TX", []byte(txNote), "OPCUA BROWSE")
	}

	browseResp, err := client.Browse(ctx, &ua.BrowseRequest{
		RequestedMaxReferencesPerNode: uint32(maxNodes),
		NodesToBrowse: []*ua.BrowseDescription{{
			NodeID:          parentID,
			BrowseDirection: ua.BrowseDirectionForward,
			ReferenceTypeID: ua.NewNumericNodeID(0, id.HierarchicalReferences),
			IncludeSubtypes: true,
			NodeClassMask:   uint32(ua.NodeClassObject | ua.NodeClassVariable | ua.NodeClassView),
			ResultMask:      uint32(ua.BrowseResultMaskAll),
		}},
	})
	if err != nil {
		if ch.ID != "" {
			recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA BROWSE ERR")
		}
		return nil, fmt.Errorf("OPC UA 浏览节点失败 (%s): %w", parentID.String(), err)
	}
	if len(browseResp.Results) == 0 || browseResp.Results[0] == nil {
		return &OPCUABrowseResult{ParentNodeID: parentID.String(), Nodes: []OPCUABrowsedNode{}}, nil
	}
	first := browseResp.Results[0]
	if first.StatusCode != ua.StatusOK {
		if ch.ID != "" {
			recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+first.StatusCode.Error()), "OPCUA BROWSE ERR")
		}
		return nil, fmt.Errorf("OPC UA 浏览节点 %s 返回状态 %s", parentID.String(), first.StatusCode)
	}

	refs := make([]*ua.ReferenceDescription, 0, len(first.References))
	refs = append(refs, first.References...)
	cp := first.ContinuationPoint
	truncated := false

	for len(cp) > 0 {
		if len(refs) >= maxNodes {
			truncated = true
			// 主动释放服务端 ContinuationPoint 防止会话资源泄漏
			_, _ = client.BrowseNext(ctx, &ua.BrowseNextRequest{
				ReleaseContinuationPoints: true,
				ContinuationPoints:        [][]byte{cp},
			})
			break
		}
		nextResp, nerr := client.BrowseNext(ctx, &ua.BrowseNextRequest{
			ReleaseContinuationPoints: false,
			ContinuationPoints:        [][]byte{cp},
		})
		if nerr != nil || len(nextResp.Results) == 0 || nextResp.Results[0] == nil {
			break
		}
		res := nextResp.Results[0]
		if res.StatusCode != ua.StatusOK {
			break
		}
		refs = append(refs, res.References...)
		cp = res.ContinuationPoint
	}
	if len(refs) > maxNodes {
		refs = refs[:maxNodes]
		truncated = true
	}

	seen := make(map[string]struct{}, len(refs))
	nodes := make([]OPCUABrowsedNode, 0, len(refs))
	varIdx := make([]int, 0, len(refs))
	varIDs := make([]*ua.NodeID, 0, len(refs))

	for _, ref := range refs {
		if ref == nil || ref.NodeID == nil || ref.NodeID.NodeID == nil {
			continue
		}
		nid := ref.NodeID.NodeID
		nidStr := nid.String()
		if _, dup := seen[nidStr]; dup {
			continue
		}
		seen[nidStr] = struct{}{}

		browseName := ""
		if ref.BrowseName != nil {
			browseName = ref.BrowseName.Name
		}
		displayName := browseName
		if ref.DisplayName != nil && strings.TrimSpace(ref.DisplayName.Text) != "" {
			displayName = ref.DisplayName.Text
		}
		if displayName == "" {
			displayName = nidStr
		}
		if filterLower != "" {
			if !strings.Contains(strings.ToLower(displayName), filterLower) &&
				!strings.Contains(strings.ToLower(browseName), filterLower) &&
				!strings.Contains(strings.ToLower(nidStr), filterLower) {
				continue
			}
		}

		nc := opcuaNodeClassLabel(ref.NodeClass)
		item := OPCUABrowsedNode{
			NodeID:      nidStr,
			BrowseName:  browseName,
			DisplayName: displayName,
			NodeClass:   nc,
			HasChildren: ref.NodeClass == ua.NodeClassObject || ref.NodeClass == ua.NodeClassView,
		}
		idx := len(nodes)
		nodes = append(nodes, item)
		if ref.NodeClass == ua.NodeClassVariable {
			varIdx = append(varIdx, idx)
			varIDs = append(varIDs, nid)
		}
	}

	// 第 2 步：对所有 Variable 子节点合并分批批量读取属性（DataType / AccessLevel / Description / 可选 Value）
	if len(varIDs) > 0 {
		attrsPerNode := 3
		if req.IncludeValues {
			attrsPerNode = 4
		}
		cfg := parseOPCUAConfig(ch)
		batchVars := cfg.MaxNodesPerRequest / attrsPerNode
		if batchVars < 10 {
			batchVars = 10
		}
		for start := 0; start < len(varIDs); start += batchVars {
			end := start + batchVars
			if end > len(varIDs) {
				end = len(varIDs)
			}
			chunkIDs := varIDs[start:end]
			readIDs := make([]*ua.ReadValueID, 0, len(chunkIDs)*attrsPerNode)
			for _, nid := range chunkIDs {
				readIDs = append(readIDs,
					&ua.ReadValueID{NodeID: nid, AttributeID: ua.AttributeIDDataType},
					&ua.ReadValueID{NodeID: nid, AttributeID: ua.AttributeIDAccessLevel},
					&ua.ReadValueID{NodeID: nid, AttributeID: ua.AttributeIDDescription},
				)
				if req.IncludeValues {
					readIDs = append(readIDs, &ua.ReadValueID{NodeID: nid, AttributeID: ua.AttributeIDValue})
				}
			}
			rResp, rErr := client.Read(ctx, &ua.ReadRequest{
				MaxAge:             0,
				NodesToRead:        readIDs,
				TimestampsToReturn: ua.TimestampsToReturnBoth,
			})
			if rErr != nil || rResp == nil {
				continue
			}
			for j := range chunkIDs {
				base := j * attrsPerNode
				node := &nodes[varIdx[start+j]]
				// DataType
				if base < len(rResp.Results) && rResp.Results[base] != nil && rResp.Results[base].Status == ua.StatusOK && rResp.Results[base].Value != nil {
					if dtNode, ok := rResp.Results[base].Value.Value().(*ua.NodeID); ok && dtNode != nil {
						node.DataTypeName, node.SuggestedDataType = mapOPCUADataType(dtNode)
					}
				}
				// AccessLevel
				if base+1 < len(rResp.Results) && rResp.Results[base+1] != nil && rResp.Results[base+1].Status == ua.StatusOK && rResp.Results[base+1].Value != nil {
					switch al := rResp.Results[base+1].Value.Value().(type) {
					case uint8:
						node.Writable = (ua.AccessLevelType(al) & ua.AccessLevelTypeCurrentWrite) != 0
					case ua.AccessLevelType:
						node.Writable = (al & ua.AccessLevelTypeCurrentWrite) != 0
					}
				}
				// Description
				if base+2 < len(rResp.Results) && rResp.Results[base+2] != nil && rResp.Results[base+2].Status == ua.StatusOK && rResp.Results[base+2].Value != nil {
					if lt, ok := rResp.Results[base+2].Value.Value().(*ua.LocalizedText); ok && lt != nil {
						node.Description = strings.TrimSpace(lt.Text)
					}
				}
				// Value
				if req.IncludeValues && base+3 < len(rResp.Results) && rResp.Results[base+3] != nil {
					dv := rResp.Results[base+3]
					node.StatusCode = opcuaStatusShortLabel(dv.Status)
					if opcuaStatusQuality(dv.Status) != QualityBad && dv.Value != nil {
						rawVal := dv.Value.Value()
						node.SampleValue = sanitizeOPCUASampleValue(rawVal)
						if node.SuggestedDataType == "" {
							node.SuggestedDataType = inferDataTypeFromGoValue(rawVal)
						}
					}
				}
				if node.SuggestedDataType == "" {
					node.SuggestedDataType = "String"
				}
			}
		}
	}

	// 文件夹/对象排前、变量按显示名排序，便于现场浏览
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].HasChildren != nodes[j].HasChildren {
			return nodes[i].HasChildren
		}
		return strings.ToLower(nodes[i].DisplayName) < strings.ToLower(nodes[j].DisplayName)
	})

	if ch.ID != "" {
		summary := fmt.Sprintf("BROWSE OK parent=%s nodes=%d vars=%d truncated=%v (%dms)",
			parentID.String(), len(nodes), len(varIDs), truncated, time.Since(started).Milliseconds())
		recordFrameWithNote(ch.ID, "RX", []byte(summary), "OPCUA BROWSE")
	}

	return &OPCUABrowseResult{
		ParentNodeID:  parentID.String(),
		TotalReturned: len(nodes),
		Truncated:     truncated,
		Nodes:         nodes,
	}, nil
}

func opcuaNodeClassLabel(nc ua.NodeClass) string {
	switch nc {
	case ua.NodeClassObject:
		return "Object"
	case ua.NodeClassVariable:
		return "Variable"
	case ua.NodeClassMethod:
		return "Method"
	case ua.NodeClassObjectType:
		return "ObjectType"
	case ua.NodeClassVariableType:
		return "VariableType"
	case ua.NodeClassReferenceType:
		return "ReferenceType"
	case ua.NodeClassDataType:
		return "DataType"
	case ua.NodeClassView:
		return "View"
	default:
		return "Unknown"
	}
}

func opcuaPolicyShortName(uri string) string {
	trimmed := strings.TrimSpace(uri)
	if trimmed == "" {
		return "None"
	}
	if idx := strings.LastIndex(trimmed, "#"); idx >= 0 && idx+1 < len(trimmed) {
		return trimmed[idx+1:]
	}
	return trimmed
}

func opcuaSecurityModeLabel(mode ua.MessageSecurityMode) string {
	switch mode {
	case ua.MessageSecurityModeNone:
		return "None"
	case ua.MessageSecurityModeSign:
		return "Sign"
	case ua.MessageSecurityModeSignAndEncrypt:
		return "SignAndEncrypt"
	default:
		return mode.String()
	}
}

func opcuaEndpointAuthLabels(ep *ua.EndpointDescription) []string {
	if ep == nil {
		return nil
	}
	seen := make(map[string]bool, len(ep.UserIdentityTokens))
	out := make([]string, 0, len(ep.UserIdentityTokens))
	for _, tok := range ep.UserIdentityTokens {
		if tok == nil {
			continue
		}
		var label string
		switch tok.TokenType {
		case ua.UserTokenTypeAnonymous:
			label = "Anonymous"
		case ua.UserTokenTypeUserName:
			label = "Username"
		case ua.UserTokenTypeCertificate:
			label = "Certificate"
		case ua.UserTokenTypeIssuedToken:
			label = "IssuedToken"
		default:
			continue
		}
		if !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	return out
}

func mapOPCUADataType(dt *ua.NodeID) (typeName string, gatewayType string) {
	if dt == nil {
		return "", ""
	}
	if dt.Namespace() == 0 && dt.Type() == ua.NodeIDTypeNumeric {
		switch dt.IntID() {
		case 1:
			return "Boolean", "Bool"
		case 2:
			return "SByte", "Int16"
		case 3:
			return "Byte", "UInt16"
		case 4:
			return "Int16", "Int16"
		case 5:
			return "UInt16", "UInt16"
		case 6:
			return "Int32", "Int32"
		case 7:
			return "UInt32", "Int32"
		case 8:
			return "Int64", "Double"
		case 9:
			return "UInt64", "Double"
		case 10:
			return "Float", "Float"
		case 11:
			return "Double", "Double"
		case 12:
			return "String", "String"
		case 13:
			return "DateTime", "String"
		case 14:
			return "Guid", "String"
		case 15:
			return "ByteString", "String"
		case 16:
			return "XmlElement", "String"
		case 17:
			return "NodeId", "String"
		case 19:
			return "StatusCode", "Int32"
		case 20:
			return "QualifiedName", "String"
		case 21:
			return "LocalizedText", "String"
		case 24:
			return "BaseDataType", ""
		case 26:
			return "Number", "Double"
		case 27:
			return "Integer", "Int32"
		case 28:
			return "UInteger", "Int32"
		case 29:
			return "Enumeration", "Int32"
		}
	}
	return dt.String(), ""
}

func inferDataTypeFromGoValue(v any) string {
	switch v.(type) {
	case bool:
		return "Bool"
	case int8, int16:
		return "Int16"
	case uint8, uint16:
		return "UInt16"
	case int32, uint32:
		return "Int32"
	case float32:
		return "Float"
	case float64, int64, uint64:
		return "Double"
	default:
		return "String"
	}
}

func sanitizeOPCUASampleValue(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Sprint(f)
		}
		return x
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Sprint(x)
		}
		return x
	case bool, int8, int16, int32, int64, uint8, uint16, uint32, uint64, string:
		return x
	case time.Time:
		if x.IsZero() {
			return ""
		}
		return x.UTC().Format(time.RFC3339)
	case *ua.LocalizedText:
		if x == nil {
			return ""
		}
		return x.Text
	case *ua.QualifiedName:
		if x == nil {
			return ""
		}
		return x.Name
	case *ua.NodeID:
		if x == nil {
			return ""
		}
		return x.String()
	case []byte:
		if len(x) <= 16 {
			return "0x" + strings.ToUpper(hex.EncodeToString(x))
		}
		return fmt.Sprintf("0x%s... (%dB)", strings.ToUpper(hex.EncodeToString(x[:16])), len(x))
	default:
		s := fmt.Sprint(x)
		if len(s) > 120 {
			return s[:120] + "..."
		}
		return s
	}
}
