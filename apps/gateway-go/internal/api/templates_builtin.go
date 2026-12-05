package api

import "maps"

// DeviceTemplateTag 定义设备点表模板中的单个相对位号。
type DeviceTemplateTag struct {
	Key         string   `json:"key"`
	Address     string   `json:"address"`
	DataType    string   `json:"dataType"`
	Unit        string   `json:"unit,omitempty"`
	Scale       float64  `json:"scale"`
	Offset      float64  `json:"offset"`
	EngMin      *float64 `json:"engMin,omitempty"`
	EngMax      *float64 `json:"engMax,omitempty"`
	Description string   `json:"description,omitempty"`
}

// DeviceTemplate 定义可复用的设备协议参数与标准点表资产（支持内置标品与用户自定义）。
type DeviceTemplate struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Vendor         string              `json:"vendor,omitempty"`
	Model          string              `json:"model,omitempty"`
	Category       string              `json:"category,omitempty"`
	Protocol       string              `json:"protocol"`
	DefaultPort    int                 `json:"defaultPort"`
	PollIntervalMs int                 `json:"pollIntervalMs"`
	DefaultParams  map[string]any      `json:"defaultParams,omitempty"`
	Tags           []DeviceTemplateTag `json:"tags"`
	Description    string              `json:"description,omitempty"`
	BuiltIn        bool                `json:"builtIn"`
	UpdatedAt      int64               `json:"updatedAt,omitempty"`
}

func floatPtr(v float64) *float64 { return &v }

func cloneTemplate(src DeviceTemplate) DeviceTemplate {
	out := src
	if src.DefaultParams != nil {
		out.DefaultParams = maps.Clone(src.DefaultParams)
	}
	out.Tags = make([]DeviceTemplateTag, len(src.Tags))
	for i, tag := range src.Tags {
		tCopy := tag
		if tag.EngMin != nil {
			v := *tag.EngMin
			tCopy.EngMin = &v
		}
		if tag.EngMax != nil {
			v := *tag.EngMax
			tCopy.EngMax = &v
		}
		out.Tags[i] = tCopy
	}
	return out
}

// builtInDeviceTemplates 返回随网关二进制内置的 8 套高频工业标品点表模板（只读，可克隆定制）。
func builtInDeviceTemplates() []DeviceTemplate {
	raw := []DeviceTemplate{
		{
			ID:             "tpl_builtin_modbus_meter",
			Name:           "三相智能电力仪表（通用标准）",
			Vendor:         "Generic / Acrel",
			Model:          "AMC72 / 3P-Meter",
			Category:       "电力仪表",
			Protocol:       "Modbus TCP",
			DefaultPort:    502,
			PollIntervalMs: 1000,
			DefaultParams: map[string]any{
				"unitId":    1,
				"byteOrder": "ABCD",
			},
			Description: "标准三相电压/电流/有功无功功率/功率因数/累计有功电能 10 点表，支持按寄存器偏移量批量实例化多台仪表。",
			BuiltIn:     true,
			Tags: []DeviceTemplateTag{
				{Key: "VoltageA", Address: "40001", DataType: "UInt16", Unit: "V", Scale: 0.1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(500), Description: "A 相电压"},
				{Key: "VoltageB", Address: "40002", DataType: "UInt16", Unit: "V", Scale: 0.1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(500), Description: "B 相电压"},
				{Key: "VoltageC", Address: "40003", DataType: "UInt16", Unit: "V", Scale: 0.1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(500), Description: "C 相电压"},
				{Key: "CurrentA", Address: "40004", DataType: "UInt16", Unit: "A", Scale: 0.01, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(400), Description: "A 相电流"},
				{Key: "CurrentB", Address: "40005", DataType: "UInt16", Unit: "A", Scale: 0.01, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(400), Description: "B 相电流"},
				{Key: "CurrentC", Address: "40006", DataType: "UInt16", Unit: "A", Scale: 0.01, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(400), Description: "C 相电流"},
				{Key: "ActivePower", Address: "40007", DataType: "Int16", Unit: "kW", Scale: 0.01, Offset: 0, Description: "总有功功率"},
				{Key: "ReactivePower", Address: "40008", DataType: "Int16", Unit: "kVar", Scale: 0.01, Offset: 0, Description: "总无功功率"},
				{Key: "PowerFactor", Address: "40009", DataType: "Int16", Unit: "", Scale: 0.001, Offset: 0, EngMin: floatPtr(-1), EngMax: floatPtr(1), Description: "总功率因数"},
				{Key: "TotalEnergy", Address: "40010", DataType: "Int32", Unit: "kWh", Scale: 0.1, Offset: 0, Description: "正向有功总电能"},
			},
		},
		{
			ID:             "tpl_builtin_modbus_vfd",
			Name:           "通用工业变频器 / VFD",
			Vendor:         "Generic / Inovance",
			Model:          "VFD-Std",
			Category:       "变频器",
			Protocol:       "Modbus TCP",
			DefaultPort:    502,
			PollIntervalMs: 500,
			DefaultParams: map[string]any{
				"unitId":    1,
				"byteOrder": "ABCD",
			},
			Description: "覆盖启停控制线圈、运行反馈、频率设定、实时输出频率/电流/母线电压/转矩及故障代码。",
			BuiltIn:     true,
			Tags: []DeviceTemplateTag{
				{Key: "RunCommand", Address: "00001", DataType: "Bool", Scale: 1, Offset: 0, Description: "启停控制命令"},
				{Key: "RunningState", Address: "10001", DataType: "Bool", Scale: 1, Offset: 0, Description: "运行状态反馈"},
				{Key: "FreqSetpoint", Address: "40001", DataType: "UInt16", Unit: "Hz", Scale: 0.01, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(50), Description: "目标频率设定"},
				{Key: "OutputFreq", Address: "30001", DataType: "UInt16", Unit: "Hz", Scale: 0.01, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(50), Description: "实时输出频率"},
				{Key: "OutputCurrent", Address: "30002", DataType: "UInt16", Unit: "A", Scale: 0.1, Offset: 0, Description: "实时输出电流"},
				{Key: "DCBusVoltage", Address: "30003", DataType: "UInt16", Unit: "V", Scale: 0.1, Offset: 0, Description: "直流母线电压"},
				{Key: "OutputTorque", Address: "30004", DataType: "Int16", Unit: "%", Scale: 0.1, Offset: 0, Description: "输出转矩百分比"},
				{Key: "FaultCode", Address: "30005", DataType: "UInt16", Scale: 1, Offset: 0, Description: "当前故障码（0 为正常）"},
			},
		},
		{
			ID:             "tpl_builtin_modbus_env",
			Name:           "工业温湿度与压差监测仪",
			Vendor:         "Generic",
			Model:          "THP-Sensor",
			Category:       "环境传感器",
			Protocol:       "Modbus TCP",
			DefaultPort:    502,
			PollIntervalMs: 2000,
			DefaultParams: map[string]any{
				"unitId":    1,
				"byteOrder": "ABCD",
			},
			Description: "洁净室 / 仓库 / 机房环境监控通用点表（温度、湿度、露点、压差、越限报警）。",
			BuiltIn:     true,
			Tags: []DeviceTemplateTag{
				{Key: "Temperature", Address: "30001", DataType: "Int16", Unit: "°C", Scale: 0.1, Offset: 0, EngMin: floatPtr(-40), EngMax: floatPtr(85), Description: "环境温度"},
				{Key: "Humidity", Address: "30002", DataType: "UInt16", Unit: "%RH", Scale: 0.1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(100), Description: "相对湿度"},
				{Key: "DewPoint", Address: "30003", DataType: "Int16", Unit: "°C", Scale: 0.1, Offset: 0, Description: "露点温度"},
				{Key: "DiffPressure", Address: "30004", DataType: "Int16", Unit: "Pa", Scale: 0.1, Offset: 0, Description: "洁净室压差"},
				{Key: "AlarmActive", Address: "10001", DataType: "Bool", Scale: 1, Offset: 0, Description: "温湿度越限报警"},
			},
		},
		{
			ID:             "tpl_builtin_s7_station",
			Name:           "Siemens S7-1500 标准产线工位",
			Vendor:         "Siemens",
			Model:          "S7-1500 / S7-1200",
			Category:       "PLC 产线",
			Protocol:       "Siemens Profinet",
			DefaultPort:    102,
			PollIntervalMs: 500,
			DefaultParams: map[string]any{
				"rack":    0,
				"slot":    1,
				"pduSize": "960",
			},
			Description: "支持 {{db}} 数据块号占位符（如 301 / 302），快速复制同结构多工位 DB 块点表。",
			BuiltIn:     true,
			Tags: []DeviceTemplateTag{
				{Key: "CycleTime", Address: "DB{{db}}.Real0", DataType: "Float", Unit: "s", Scale: 1, Offset: 0, Description: "单件加工节拍"},
				{Key: "GoodCount", Address: "DB{{db}}.DInt4", DataType: "Int32", Unit: "pcs", Scale: 1, Offset: 0, Description: "累计良品数"},
				{Key: "RejectCount", Address: "DB{{db}}.DInt8", DataType: "Int32", Unit: "pcs", Scale: 1, Offset: 0, Description: "累计不良数"},
				{Key: "SpindleTemp", Address: "DB{{db}}.Real12", DataType: "Float", Unit: "°C", Scale: 1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(120), Description: "主轴温度"},
				{Key: "MotorCurrent", Address: "DB{{db}}.Real16", DataType: "Float", Unit: "A", Scale: 1, Offset: 0, Description: "主电机电流"},
				{Key: "AutoRunning", Address: "DB{{db}}.DBX20.0", DataType: "Bool", Scale: 1, Offset: 0, Description: "自动运行中"},
				{Key: "FaultAlarm", Address: "DB{{db}}.DBX20.1", DataType: "Bool", Scale: 1, Offset: 0, Description: "工位综合故障"},
				{Key: "EStopActive", Address: "DB{{db}}.DBX20.2", DataType: "Bool", Scale: 1, Offset: 0, Description: "急停触发"},
			},
		},
		{
			ID:             "tpl_builtin_opcua_cnc",
			Name:           "通用 CNC 离散制造机床",
			Vendor:         "Generic",
			Model:          "CNC-OPCUA",
			Category:       "CNC 机床",
			Protocol:       "OPC UA",
			DefaultPort:    4840,
			PollIntervalMs: 1000,
			DefaultParams: map[string]any{
				"acquisitionMode":  "subscription",
				"publishInterval":  250,
				"samplingInterval": -1,
				"queueSize":        2,
				"deadbandType":     "None",
				"timestampSource":  "gateway",
				"securityMode":     "None",
				"securityPolicy":   "None",
				"authType":         "Anonymous",
			},
			Description: "基于 OPC UA Subscription 变化订阅，支持 {{prefix}} 节点前缀占位符（如 CNC_Workshop / Line1）。",
			BuiltIn:     true,
			Tags: []DeviceTemplateTag{
				{Key: "SpindleTemp", Address: "ns=2;s={{prefix}}.SpindleTemp", DataType: "Float", Unit: "°C", Scale: 1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(120), Description: "主轴实时温度"},
				{Key: "SpindleRPM", Address: "ns=2;s={{prefix}}.SpindleRPM", DataType: "Int32", Unit: "rpm", Scale: 1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(18000), Description: "主轴转速"},
				{Key: "FeedOverride", Address: "ns=2;s={{prefix}}.FeedOverride", DataType: "Float", Unit: "%", Scale: 1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(150), Description: "进给倍率"},
				{Key: "MachineRunning", Address: "ns=2;s={{prefix}}.MachineRunning", DataType: "Bool", Scale: 1, Offset: 0, Description: "机床运行状态"},
				{Key: "ActiveProgram", Address: "ns=2;s={{prefix}}.ActiveProgram", DataType: "String", Scale: 1, Offset: 0, Description: "当前执行加工程序号"},
				{Key: "AlarmCode", Address: "ns=2;s={{prefix}}.AlarmCode", DataType: "Int32", Scale: 1, Offset: 0, Description: "当前报警代码"},
			},
		},
		{
			ID:             "tpl_builtin_melsec_packer",
			Name:           "三菱 FX5U / Q 系列标准包装机",
			Vendor:         "Mitsubishi",
			Model:          "FX5U / Q-Series",
			Category:       "PLC 产线",
			Protocol:       "Mitsubishi MELSEC",
			DefaultPort:    5007,
			PollIntervalMs: 1000,
			DefaultParams: map[string]any{
				"byteOrder": "little",
			},
			Description: "三菱 MC 3E 协议标准包装产线 D/M 软元件点表，支持整体软元件地址偏移批量扩展。",
			BuiltIn:     true,
			Tags: []DeviceTemplateTag{
				{Key: "PackCount", Address: "D100", DataType: "Int32", Unit: "pcs", Scale: 1, Offset: 0, Description: "当日累计包装件数"},
				{Key: "LineSpeed", Address: "D102", DataType: "Int16", Unit: "ppm", Scale: 1, Offset: 0, Description: "当前包装速度"},
				{Key: "SealTemp", Address: "D104", DataType: "Int16", Unit: "°C", Scale: 0.1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(260), Description: "热封刀温度"},
				{Key: "FilmTension", Address: "D106", DataType: "Int16", Unit: "N", Scale: 0.1, Offset: 0, Description: "包材膜张力"},
				{Key: "Running", Address: "M10", DataType: "Bool", Scale: 1, Offset: 0, Description: "包装机运行状态"},
				{Key: "AlarmFlag", Address: "M11", DataType: "Bool", Scale: 1, Offset: 0, Description: "设备报警标志"},
				{Key: "EStop", Address: "M12", DataType: "Bool", Scale: 1, Offset: 0, Description: "急停按钮状态"},
			},
		},
		{
			ID:             "tpl_builtin_bacnet_ahu",
			Name:           "暖通空调 AHU / 冷却塔标准对象",
			Vendor:         "Generic",
			Model:          "AHU-BACnet",
			Category:       "楼宇暖通",
			Protocol:       "BACnet/IP",
			DefaultPort:    47808,
			PollIntervalMs: 2000,
			DefaultParams:  map[string]any{},
			Description:    "厂务空调机组送/回风温度、风机频率、风阀开度、运行与滤网压差报警标准 BACnet 对象点表。",
			BuiltIn:        true,
			Tags: []DeviceTemplateTag{
				{Key: "SupplyAirTemp", Address: "AI:1", DataType: "Float", Unit: "°C", Scale: 1, Offset: 0, Description: "送风温度"},
				{Key: "ReturnAirTemp", Address: "AI:2", DataType: "Float", Unit: "°C", Scale: 1, Offset: 0, Description: "回风温度"},
				{Key: "FanFreqCmd", Address: "AO:1", DataType: "Float", Unit: "Hz", Scale: 1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(50), Description: "风机频率控制"},
				{Key: "DamperPosition", Address: "AO:2", DataType: "Float", Unit: "%", Scale: 1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(100), Description: "新风阀开度"},
				{Key: "FanStatus", Address: "BI:1", DataType: "Bool", Scale: 1, Offset: 0, Description: "风机运行反馈"},
				{Key: "FilterDirtyAlarm", Address: "BI:2", DataType: "Bool", Scale: 1, Offset: 0, Description: "初效滤网压差报警"},
			},
		},
		{
			ID:             "tpl_builtin_http_status",
			Name:           "通用设备状态 JSON Web API",
			Vendor:         "Generic",
			Model:          "REST-JSON",
			Category:       "通用接口",
			Protocol:       "HTTP / REST API",
			DefaultPort:    80,
			PollIntervalMs: 2000,
			DefaultParams: map[string]any{
				"mode":           "poll",
				"scheme":         "http",
				"method":         "GET",
				"endpoint":       "/api/status",
				"responseFormat": "json",
				"authType":       "none",
			},
			Description: "面向提供 REST JSON 状态接口的智能仪表 / AOI / 视觉检测设备标准采集模板。",
			BuiltIn:     true,
			Tags: []DeviceTemplateTag{
				{Key: "Online", Address: "$.status.online", DataType: "Bool", Scale: 1, Offset: 0, Description: "设备在线状态"},
				{Key: "Temperature", Address: "$.metrics.temperature", DataType: "Float", Unit: "°C", Scale: 1, Offset: 0, Description: "核心温度"},
				{Key: "SpeedRPM", Address: "$.metrics.rpm", DataType: "Int32", Unit: "rpm", Scale: 1, Offset: 0, Description: "运行转速"},
				{Key: "YieldRate", Address: "$.metrics.yieldRate", DataType: "Float", Unit: "%", Scale: 1, Offset: 0, EngMin: floatPtr(0), EngMax: floatPtr(100), Description: "良率统计"},
			},
		},
	}

	out := make([]DeviceTemplate, len(raw))
	for i, item := range raw {
		out[i] = cloneTemplate(item)
	}
	return out
}
