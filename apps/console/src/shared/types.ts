/**
 * 平台统一数据模型（PRD §10）。
 * 关键原则：一个位号模型贯穿全系统 —— 网关引擎、控制台、存储、Historian 共用本定义。
 */

/** 平台支持的南向协议（12 种，成熟度分阶段见 PRD §4.2） */
export type Protocol =
  | 'Siemens Profinet'
  | 'OPC UA'
  | 'Modbus TCP'
  | 'EtherNet/IP (Rockwell)'
  | 'Mitsubishi MELSEC'
  | 'Omron FINS'
  | 'MQTT / Sparkplug B'
  | 'BACnet/IP'
  | 'IEC 60870-5-104'
  | 'SNMP'
  | 'SQL / RDB'
  | 'HTTP / REST API';

/** 位号数据类型（网关原始类型；P0 阶段支持 Bool/Int16/Float） */
export type DataType = 'Bool' | 'Int16' | 'UInt16' | 'Int32' | 'Float' | 'Double' | 'String';

/** 通讯质量（继承 OPC 质量思想） */
export type Quality = 'Good' | 'Uncertain' | 'Bad';

/** 通道（南向连接实例） */
export interface Channel {
  id: string;
  /** 通道名称，全局唯一，展示用 */
  name: string;
  protocol: Protocol;
  host: string;
  port: number;
  enabled: boolean;
  /** 采集周期（毫秒） */
  pollIntervalMs: number;
  /**
   * 协议专属参数，键值随协议不同（结构由 paramSchemas 约束）。
   * driver 为 PoC 阶段驱动覆盖项（如 'simulation'），正式通道不设置。
   */
  params: Record<string, string | number | boolean> & { driver?: string };
}

/** 位号：最小采集/展示/存储单元 */
export interface Tag {
  id: string;
  channelId: string;
  /** 全局唯一，推荐 "Channel.Tag" 命名 */
  name: string;
  /** 协议地址（如 DB301.Real10 / 40001 / ns=3;s=...） */
  address: string;
  dataType: DataType;
  unit: string;
  /** 标度变换：工程值 = 原始值 * scale + offset */
  scale: number;
  offset: number;
  /** 工程量程（Historian 归一化与量程告警依赖；可缺省） */
  engMin?: number;
  engMax?: number;
  description?: string;
}

/** 位号实时值更新（WS 批量推送 / REST 快照） */
export interface TagValueUpdate {
  id: string;
  value: number | string | boolean;
  quality: Quality;
  /** epoch ms */
  ts: number;
}

export type ChannelState = 'online' | 'offline' | 'connecting' | 'error' | 'disabled';

export interface ChannelStatus {
  id: string;
  state: ChannelState;
  detail?: string;
  lastError?: string;
  /** 最近一次成功往返耗时 */
  rttMs?: number;
}

/** TDengine 存储管道状态（PRD M9 / D6 决策） */
export interface StorageStatus {
  engine: 'tdengine';
  state: 'online' | 'offline' | 'disabled';
  /** 待写入队列长度 */
  queued: number;
  /** 累计写入点数 */
  written: number;
  /** 因无法入库被丢弃的点数（非数值非布尔、队列溢出） */
  dropped?: number;
  error?: string;
}

/** 告警规则（PRD FR-M10-01 最小集：限值告警 + 回差） */
export interface AlarmRule {
  id: string;
  tagId: string;
  /** high 越上限 / low 越下限 / deviation 偏差 |值-基准| / roc 变化率 |Δ值|每秒 */
  kind: 'high' | 'low' | 'deviation' | 'roc';
  threshold: number;
  /** deviation 模式的基准值（设定点）；其余模式忽略 */
  reference?: number;
  /** 回差（消除临界抖动）：high 规则回落到 threshold - hysteresis 以下才清除 */
  hysteresis: number;
  /** B4 风暴抑制：同规则两次 Active 触发的最小间隔（秒）；0/缺省 = 不抑制（振荡可能刷屏） */
  minIntervalSec?: number;
  enabled: boolean;
  message?: string;
}

export interface AlarmEvent {
  id: string;
  ruleId: string;
  tagId: string;
  tagName: string;
  channel: string;
  state: 'Active' | 'Cleared';
  kind: 'high' | 'low' | 'deviation' | 'roc';
  threshold: number;
  value: number;
  ts: number;
  message?: string;
  ack?: { user: string; ts: number; note?: string };
}

/** 告警通知配置：通用 Webhook + 钉钉机器人（支持加签）+ 企业微信机器人 + SMTP 邮件 */
export interface NotificationConfig {
  /** 总开关（停用时全部渠道不推送） */
  enabled: boolean;
  /** 通用 Webhook：POST JSON { event, tagName, kind, value, threshold, ts, message } */
  webhookUrl: string;
  /** 只读：网关已存有该值。GET 不回传密钥原文，提交空值表示保持不变 */
  webhookUrlSet?: boolean;
  dingtalk: DingTalkConfig;
  wecom: WecomConfig;
  email: EmailConfig;
  /** #12 消息标题模板（email 主题等）；缺省用 DEFAULT_NOTIFY_TEMPLATE.title */
  titleTemplate?: string;
  /** #12 消息正文模板（webhook message/钉钉/企微 markdown/邮件正文）；缺省用 DEFAULT_NOTIFY_TEMPLATE.body */
  bodyTemplate?: string;
}

/** #12 模板可用变量：{tagName} {channel} {kind} {kindText} {state} {stateText} {value} {threshold} {message} {time} */
export const NOTIFY_TEMPLATE_VARIABLES = [
  'tagName', 'channel', 'kind', 'kindText', 'state', 'stateText', 'value', 'threshold', 'message', 'time',
] as const;

export const DEFAULT_NOTIFY_TEMPLATE = {
  title: '[FactoryBridge 告警] {tagName} {stateText}',
  body: '位号 {tagName}（通道 {channel}）{kindText}，阈值 {threshold}，当前值 {value}。{message}',
} as const;

export interface DingTalkConfig {
  enabled: boolean;
  webhookUrl: string;
  webhookUrlSet?: boolean;
  /** 加签密钥（安全设置选"加签"时必填） */
  secret: string;
  secretSet?: boolean;
}

export interface WecomConfig {
  enabled: boolean;
  webhookUrl: string;
  webhookUrlSet?: boolean;
}

export interface EmailConfig {
  enabled: boolean;
  host: string;
  port: number;
  username: string;
  password: string;
  passwordSet?: boolean;
  /** 收件人（逗号分隔多个） */
  to: string;
  /** 465 端口通常为 true（隐式 TLS），587 为 false（STARTTLS） */
  secure: boolean;
}

// ===== Phase 1 收尾模型：存储任务 / 配方 / 脚本 / 告警确认 =====

/** 存储任务触发模式（PRD FR-M4-02） */
export type StorageTrigger =
  | { mode: 'cycle'; intervalMs: number }
  | { mode: 'deadband'; tagId: string; deadband: number }
  | { mode: 'edge'; tagId: string; edge: 'rising' | 'falling' }
  | { mode: 'expression'; expression: string };

export interface StorageTask {
  id: string;
  name: string;
  enabled: boolean;
  /** 目标表（自动建于配置库） */
  tableName: string;
  trigger: StorageTrigger;
  /** 列映射：任务表列名 → 位号 */
  mappings: Array<{ column: string; tagId: string }>;
}

/** 配方（PRD M6）：参数集绑定到位号，批量下发 */
export interface Recipe {
  id: string;
  name: string;
  description: string;
  items: Array<{ tagId: string; value: number | string | boolean }>;
  updatedAt: number;
  /** FR-M6-03 版本号：新建为 1，参数集(items)变更保存时 +1 */
  version?: number;
}

/** FR-M6-04 配方下发记录（网关持久化，最近 200 条） */
export interface RecipeDownloadRecord {
  id: string;
  recipeId: string;
  recipeName: string;
  version: number;
  at: number;
  by: string;
  ok: boolean;
  okCount: number;
  totalCount: number;
}

/** 边缘脚本触发方式（决策 D5：JS 沙箱） */
export type ScriptTrigger =
  | { type: 'interval'; intervalMs: number }
  | { type: 'tagChange'; tagId: string }
  | { type: 'manual' };

export interface Script {
  id: string;
  name: string;
  description: string;
  code: string;
  trigger: ScriptTrigger;
  enabled: boolean;
}

/** 告警确认信息（PRD FR-M10-01） */
export interface AlarmAck {
  user: string;
  ts: number;
  note?: string;
}
