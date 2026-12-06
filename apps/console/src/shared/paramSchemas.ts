import type { Protocol } from './types';

/**
 * 协议参数声明式 Schema（PRD §2.2「一份 schema 三处使用」）：
 *   1. 网关侧参数校验
 *   2. 控制台动态表单渲染（替代手写 per-protocol if/else）
 *   3. 配置导入导出校验
 * 覆盖平台全部 12 种工业南向协议。
 */

export interface ParamFieldOption {
  value: string;
  label: string;
}

export interface ParamField {
  key: string;
  label: string;
  type: 'number' | 'text' | 'password' | 'select' | 'boolean';
  options?: ParamFieldOption[];
  min?: number;
  max?: number;
  step?: number;
  default: string | number | boolean;
  help?: string;
  required?: boolean;
}

export const PROTOCOL_PARAM_SCHEMAS: Partial<Record<Protocol, ParamField[]>> = {
  'Modbus TCP': [
    {
      key: 'framing',
      label: 'Transport Framing',
      type: 'select',
      default: 'tcp',
      options: [
        { value: 'tcp', label: 'Modbus TCP (MBAP)' },
        { value: 'rtu-over-tcp', label: 'Modbus RTU over TCP (CRC-16 / Serial Server)' },
      ],
      help: 'Standard Ethernet PLC uses TCP; RS-485 serial-to-Ethernet gateways use RTU over TCP',
    },
    { key: 'slaveId', label: 'Slave / Unit ID', type: 'number', min: 1, max: 247, default: 1, required: true },
    {
      key: 'byteOrder32',
      label: '32-bit Byte Order',
      type: 'select',
      default: 'CDAB',
      options: [
        { value: 'ABCD', label: 'ABCD (Big-Endian)' },
        { value: 'CDAB', label: 'CDAB (Word Swap)' },
        { value: 'DCBA', label: 'DCBA (Little-Endian)' },
        { value: 'BADC', label: 'BADC (Byte Swap)' },
      ],
      help: 'Float/DInt 寄存器字节序',
    },
    {
      key: 'addressingModel',
      label: 'Addressing Base',
      type: 'select',
      default: '1',
      options: [
        { value: '1', label: '1-based (40001 → offset 0)' },
        { value: '0', label: '0-based (40000 → offset 0)' },
      ],
    },
    { key: 'maxHoldingRegisters', label: 'Max Read Registers', type: 'number', min: 1, max: 125, default: 120 },
  ],

  'Siemens Profinet': [
    {
      key: 's7Model',
      label: 'PLC Family',
      type: 'select',
      default: 'S7-1500',
      options: [
        { value: 'S7-1500', label: 'S7-1500' },
        { value: 'S7-1200', label: 'S7-1200' },
        { value: 'S7-300', label: 'S7-300' },
        { value: 'S7-400', label: 'S7-400' },
        { value: 'S7-200 SMART', label: 'S7-200 SMART' },
      ],
    },
    { key: 'rack', label: 'Rack Number', type: 'number', min: 0, max: 7, default: 0 },
    { key: 'slot', label: 'CPU Slot', type: 'number', min: 0, max: 31, default: 1 },
    {
      key: 's7ConnectionType',
      label: 'Connection Type',
      type: 'select',
      default: 'OP',
      options: [
        { value: 'OP', label: 'OP (Visualization)' },
        { value: 'PG', label: 'PG (Engineering)' },
        { value: 'Basic', label: 'Basic (S7-1200/1500)' },
      ],
    },
    {
      key: 'pduSize',
      label: 'Negotiated PDU Size (Bytes)',
      type: 'select',
      default: 480,
      options: [
        { value: '240', label: '240' },
        { value: '480', label: '480' },
        { value: '960', label: '960 (S7-1500)' },
      ],
    },
  ],

  'OPC UA': [
    { key: 'endpointUrl', label: 'Endpoint URL', type: 'text', default: 'opc.tcp://127.0.0.1:4840/', required: true },
    {
      key: 'acquisitionMode',
      label: '采集模式',
      type: 'select',
      default: 'subscription',
      options: [
        { value: 'subscription', label: '变化订阅 (Subscription · 推荐)' },
        { value: 'poll', label: '批量周期轮询 (Batched Poll)' },
      ],
      help: 'Subscription 由服务器按变化主动推送并支持死区过滤；Poll 按采集周期单次批量读取',
    },
    {
      key: 'publishInterval',
      label: '发布周期 (Publish Interval ms)',
      type: 'number',
      min: 50,
      max: 60000,
      default: 250,
      help: '服务端打包推送变化通知的间隔（毫秒）',
    },
    {
      key: 'samplingInterval',
      label: '采样周期 (Sampling Interval ms)',
      type: 'number',
      min: -1,
      max: 60000,
      default: -1,
      help: '-1 表示自动跟随发布周期',
    },
    {
      key: 'queueSize',
      label: '队列深度 (Queue Size)',
      type: 'number',
      min: 1,
      max: 100,
      default: 1,
      help: '单监控项服务端缓存深度，高速变化位号可调大',
    },
    {
      key: 'deadbandType',
      label: '死区过滤 (Deadband)',
      type: 'select',
      default: 'None',
      options: [
        { value: 'None', label: '不启用 (None)' },
        { value: 'Absolute', label: '绝对死区 (Absolute)' },
        { value: 'Percent', label: '百分比死区 (Percent)' },
      ],
      help: '仅作用于数值型位号，过滤微小噪声波动',
    },
    {
      key: 'deadbandValue',
      label: '死区阈值 (Deadband Value)',
      type: 'number',
      min: 0,
      max: 1000000,
      default: 0,
    },
    {
      key: 'timestampSource',
      label: '时间戳来源',
      type: 'select',
      default: 'gateway',
      options: [
        { value: 'gateway', label: '网关时钟（推荐 · 抗 PLC 未对时偏差）' },
        { value: 'source', label: 'PLC 源时间戳 (SourceTimestamp)' },
      ],
    },
    {
      key: 'securityMode',
      label: '安全模式 (Security Mode)',
      type: 'select',
      default: 'None',
      options: [
        { value: 'None', label: 'None（无加密）' },
        { value: 'Sign', label: 'Sign（仅签名）' },
        { value: 'SignAndEncrypt', label: 'SignAndEncrypt（签名并加密）' },
      ],
    },
    {
      key: 'securityPolicy',
      label: '安全策略 (Security Policy)',
      type: 'select',
      default: 'None',
      options: [
        { value: 'None', label: 'None' },
        { value: 'Basic256Sha256', label: 'Basic256Sha256（工业主流）' },
        { value: 'Aes128_Sha256_RsaOaep', label: 'Aes128_Sha256_RsaOaep' },
        { value: 'Aes256_Sha256_RsaPss', label: 'Aes256_Sha256_RsaPss' },
        { value: 'Basic256', label: 'Basic256（兼容旧设备）' },
        { value: 'Basic128Rsa15', label: 'Basic128Rsa15（兼容旧设备）' },
      ],
    },
    {
      key: 'authType',
      label: '身份认证 (Authentication)',
      type: 'select',
      default: 'Anonymous',
      options: [
        { value: 'Anonymous', label: 'Anonymous（匿名）' },
        { value: 'Username', label: 'Username / Password（账密）' },
        { value: 'Certificate', label: 'X.509 Certificate（证书）' },
      ],
    },
    { key: 'username', label: '用户名 (Username)', type: 'text', default: '', help: '支持 ${ENV:VAR} 引用环境变量' },
    { key: 'password', label: '密码 (Password)', type: 'password', default: '', help: '支持 ${ENV:VAR} 引用环境变量，保存后只写不读' },
    { key: 'certFile', label: '客户端应用证书路径 (可选)', type: 'text', default: '', help: '支持 PEM / DER；留空自动使用网关内置自签证书' },
    { key: 'keyFile', label: '客户端 RSA 私钥路径 (可选)', type: 'text', default: '', help: '支持 PKCS#1 / PKCS#8 PEM；留空自动使用网关内置私钥' },
    { key: 'userCertFile', label: 'X.509 用户认证证书路径 (可选)', type: 'text', default: '', help: '留空时默认复用客户端应用证书' },
    { key: 'maxNodesPerRequest', label: '单批节点上限', type: 'number', min: 10, max: 500, default: 100, help: '单次 Read/Monitor 分批大小，避免触发 PLC BadTooManyOperations' },
  ],

  'Mitsubishi MELSEC': [
    {
      key: 'byteOrder',
      label: '字数据字节序',
      type: 'select',
      default: 'little',
      options: [
        { value: 'little', label: 'Little-Endian (标准三菱 Q / FX5U / iQ-R)' },
        { value: 'big', label: 'Big-Endian (兼容旧模拟器)' },
      ],
      help: '真实三菱 MC 3E PLC 为小端字序；仅对接旧模拟器时切为 big',
    },
  ],

  'Omron FINS': [
    { key: 'sourceNode', label: '本地节点号 (SA1)', type: 'number', min: 0, max: 254, default: 1 },
    { key: 'destNode', label: '目标节点号 (DA1)', type: 'number', min: 0, max: 254, default: 1 },
    {
      key: 'skipHandshake',
      label: '跳过 FINS/TCP 节点握手',
      type: 'boolean',
      default: false,
      help: '真实 CJ2/NJ/NX PLC 请保持关闭；仅对接无握手模拟器时开启',
    },
  ],

  'EtherNet/IP (Rockwell)': [
    {
      key: 'slot',
      label: 'CPU 槽位号 (Slot)',
      type: 'number',
      min: 0,
      max: 16,
      default: 1,
      help: 'ControlLogix/CompactLogix 控制器所在槽位，常见为 0 或 1',
    },
    {
      key: 'legacyUnconnected',
      label: '兼容旧版 Unconnected 封装',
      type: 'boolean',
      default: false,
      help: '默认使用标准 CIP 0x52 Unconnected Send；仅对接旧模拟器时开启',
    },
  ],

  'MQTT / Sparkplug B': [
    {
      key: 'brokerUrl',
      label: 'Broker URL',
      type: 'text',
      default: 'mqtt://127.0.0.1:1883',
      required: true,
      help: '源 MQTT Broker 地址（位号地址 = 订阅主题）',
    },
    {
      key: 'payloadMode',
      label: 'Payload 解析',
      type: 'select',
      default: 'json',
      options: [
        { value: 'json', label: 'JSON（按 jsonPath 取字段）' },
        { value: 'raw', label: '原始值（数字/布尔/字符串）' },
      ],
    },
    {
      key: 'jsonPath',
      label: 'JSON 字段路径',
      type: 'text',
      default: 'value',
      help: '点分路径，如 value 或 data.temp；payloadMode=json 时生效',
    },
    { key: 'qos', label: 'QoS', type: 'select', default: '0', options: [{ value: '0', label: '0 (至多一次)' }, { value: '1', label: '1 (至少一次)' }] },
    { key: 'username', label: 'Username', type: 'text', default: '' },
    { key: 'password', label: 'Password', type: 'password', default: '', help: '留空表示保持已存口令不变' },
  ],

  'IEC 60870-5-104': [
    { key: 'commonAddress', label: '公共地址（站地址）', type: 'number', min: 1, max: 65535, default: 1, required: true },
    { key: 'kValue', label: 'K 值（最大未确认帧）', type: 'number', min: 1, max: 32767, default: 12 },
  ],

  'BACnet/IP': [
    {
      key: 'localPort',
      label: '本地 UDP 端口',
      type: 'number',
      min: 47808,
      max: 65535,
      default: 47808,
      help: '保持 47808（BACnet/IP 标准端口）',
    },
    { key: 'apduTimeout', label: 'APDU 超时 (ms)', type: 'number', min: 200, max: 10000, default: 1500 },
    { key: 'retries', label: '重试次数', type: 'number', min: 0, max: 5, default: 2 },
  ],

  'SNMP': [
    {
      key: 'snmpVersion',
      label: 'SNMP 版本',
      type: 'select',
      default: '2c',
      options: [
        { value: '2c', label: 'v2c' },
        { value: '1', label: 'v1' },
      ],
      required: true,
    },
    { key: 'community', label: 'Community', type: 'password', default: 'public', required: true, help: '留空表示保持已存团体字不变' },
    { key: 'timeoutMs', label: '超时 (ms)', type: 'number', min: 200, max: 10000, default: 1500 },
    { key: 'retries', label: '重试次数', type: 'number', min: 0, max: 5, default: 1 },
  ],

  'SQL / RDB': [
    {
      key: 'dbEngine',
      label: '数据库类型',
      type: 'select',
      default: 'mysql',
      required: true,
      options: [
        { value: 'mysql', label: 'MySQL / MariaDB (3306)' },
        { value: 'mssql', label: 'SQL Server / MSSQL (1433)' },
        { value: 'postgres', label: 'PostgreSQL (5432)' },
        { value: 'oracle', label: 'Oracle Database (1521)' },
        { value: 'sqlite', label: '本地 SQLite 文件 (.db / 只读)' },
      ],
      help: '纯 Go 驱动直连，无需额外安装 ODBC、Oracle Instant Client 或 CGO 运行库',
    },
    {
      key: 'database',
      label: '数据库名 / 服务名 (Database / Service)',
      type: 'text',
      default: '',
      help: '目标库名（如 aoi_db / mes_local）；Oracle 填 Service Name（如 ORCL / XEPDB1）',
    },
    {
      key: 'filePath',
      label: 'SQLite 文件路径',
      type: 'text',
      default: '',
      help: '网关本机或共享盘上的 .db 绝对路径（强制 mode=ro 只读挂载，避免锁死设备写入）',
    },
    { key: 'username', label: '只读账号 (Username)', type: 'text', default: '', help: '建议使用仅具备 SELECT 权限的只读账户' },
    { key: 'password', label: '口令 (Password)', type: 'password', default: '', help: '支持 ${ENV:VAR} 环境变量引用；留空表示保持已存口令不变' },
    {
      key: 'sslMode',
      label: 'TLS / SSL 模式',
      type: 'select',
      default: 'disable',
      options: [
        { value: 'disable', label: 'disable（内网明文）' },
        { value: 'skip-verify', label: 'skip-verify（加密不校验自签证书）' },
        { value: 'require', label: 'require（加密并校验 CA 证书）' },
        { value: 'verify-full', label: 'verify-full（严格校验证书链与主机名）' },
      ],
    },
    {
      key: 'tlsCaPath',
      label: '自定义 CA 证书 / Wallet 路径（可选）',
      type: 'text',
      default: '',
      help: 'PEM CA 根证书文件路径（Oracle 模式可填 Wallet 目录）；留空则使用系统根证书',
    },
    {
      key: 'tlsServerName',
      label: 'TLS 证书主机名 / SNI（可选）',
      type: 'text',
      default: '',
      help: '用于 verify-full / require 模式下校验服务端证书 CN/SAN 主机名',
    },
    {
      key: 'queryMode',
      label: '采集模式',
      type: 'select',
      default: 'latest_row',
      required: true,
      options: [
        { value: 'latest_row', label: '宽表最新行 (latest_row)' },
        { value: 'incremental', label: '增量游标流 (incremental)' },
        { value: 'key_value', label: '纵表键值对 (key_value / EAV)' },
        { value: 'custom_sql', label: '自定义只读 SQL (custom_sql)' },
      ],
      help: '宽表最新行适合实时状态表；增量游标流适合 AOI/检验结果流水表（断点续采）',
    },
    { key: 'table', label: '目标表 / 视图名', type: 'text', default: '', help: '支持 table 或 schema.table（如 dbo.aoi_results）' },
    { key: 'orderByColumn', label: '排序列 (Order By)', type: 'text', default: '', help: '用于取最新一行（如 id / update_time）' },
    { key: 'cursorColumn', label: '增量游标列 (Cursor)', type: 'text', default: '', help: '单调递增的自增 ID 或时间戳列，网关自动持久化水位线' },
    {
      key: 'startFrom',
      label: '首次启动起点',
      type: 'select',
      default: 'latest',
      options: [
        { value: 'latest', label: 'latest（仅采新产生记录，避免历史洪峰）' },
        { value: 'beginning', label: 'beginning（从表头补采历史记录）' },
      ],
    },
    { key: 'batchSize', label: '单次最大行数 (Batch Size)', type: 'number', min: 1, max: 500, default: 50, help: '增量模式每次轮询最多拉取的记录数（1~500）' },
    { key: 'keyColumn', label: '键列名 (Key Column)', type: 'text', default: 'tag_name', help: '纵表存放点位键名的列，对应位号地址 kv:<键名>' },
    { key: 'valueColumn', label: '值列名 (Value Column)', type: 'text', default: 'tag_value', help: '纵表存放点位值的列' },
    { key: 'whereClause', label: '可选过滤条件 (WHERE)', type: 'text', default: '', help: '只读条件表达式（不含 WHERE 关键字，如 line_id = 1）' },
    { key: 'customSql', label: '自定义只读 SELECT', type: 'text', default: '', help: '仅允许单条 SELECT / WITH 查询；可选 {{cursor}} 占位符与游标列联动' },
    { key: 'timestampColumn', label: '业务时间戳列（可选）', type: 'text', default: '', help: '用于数据新鲜度检测（结合过期阈值降级质量码为 Uncertain）' },
    { key: 'staleTimeoutSec', label: '数据过期阈值 (秒)', type: 'number', min: 0, max: 86400, default: 0, help: '0 表示不检查；若行时间戳距今超过该秒数则标记 Uncertain' },
    { key: 'queryTimeoutSec', label: '单次查询超时 (秒)', type: 'number', min: 1, max: 30, default: 5, help: '强超时上限，防止慢查询拖垮采集线程' },
    { key: 'writeEnabled', label: '启用受控参数化反写（仅管理员）', type: 'boolean', default: false },
    { key: 'writeSqlTemplate', label: '受控反写 SQL 模板', type: 'text', default: '' },
  ],

  'HTTP / REST API': [
    {
      key: 'mode',
      label: '采集模式',
      type: 'select',
      default: 'poll',
      required: true,
      options: [
        { value: 'poll', label: '主动轮询 (Pull GET / POST)' },
        { value: 'webhook', label: '被动推送接收 (Webhook Push)' },
      ],
      help: '主动轮询自动按端点合并请求；Webhook 模式由设备主动 POST 至网关入站端点',
    },
    {
      key: 'scheme',
      label: '协议方案',
      type: 'select',
      default: 'http',
      options: [
        { value: 'http', label: 'HTTP (80)' },
        { value: 'https', label: 'HTTPS (443)' },
      ],
    },
    {
      key: 'baseUrl',
      label: '完整基准 URL（可选，优先于主机/端口）',
      type: 'text',
      default: '',
      help: '例如 http://192.168.1.50:8080 或 https://mes.plant.local',
    },
    {
      key: 'endpoint',
      label: '默认接口路径 (Endpoint)',
      type: 'text',
      default: '/api/status',
      help: '默认采集路径（如 /api/v1/telemetry）；单个位号可用 /path#$.field 覆写端点',
    },
    {
      key: 'method',
      label: '请求方法',
      type: 'select',
      default: 'GET',
      options: [
        { value: 'GET', label: 'GET' },
        { value: 'POST', label: 'POST（携带 JSON 请求体）' },
      ],
    },
    {
      key: 'requestBody',
      label: 'POST 请求体 (JSON)',
      type: 'text',
      default: '',
      help: 'POST 查询参数 JSON（如 {"deviceId":"CNC-01"}）',
    },
    {
      key: 'headersJson',
      label: '附加请求头 (JSON 对象，可选)',
      type: 'text',
      default: '',
      help: '例如 {"Accept":"application/json","X-Plant":"L1"}（支持 ${ENV:VAR}）',
    },
    {
      key: 'responseFormat',
      label: '响应解析格式',
      type: 'select',
      default: 'json',
      required: true,
      options: [
        { value: 'json', label: 'JSON（支持嵌套与 $.items[code=T1].val）' },
        { value: 'xml', label: 'XML（xml:Root/Node 或 @attr）' },
        { value: 'regex', label: '纯文本 / Prometheus（regex:捕获组）' },
      ],
    },
    {
      key: 'authType',
      label: '认证方式',
      type: 'select',
      default: 'none',
      options: [
        { value: 'none', label: '无认证 (None)' },
        { value: 'basic', label: 'HTTP Basic 账密认证' },
        { value: 'bearer', label: '静态 Bearer Token' },
        { value: 'api_key', label: 'API Key（Header 或 Query）' },
        { value: 'login_token', label: '动态登录换票 (Login Token + 401 自动续期)' },
      ],
    },
    { key: 'username', label: '用户名 (Username)', type: 'text', default: '' },
    { key: 'password', label: '口令 (Password)', type: 'password', default: '', help: '支持 ${ENV:VAR}；留空保持已存口令不变' },
    { key: 'token', label: 'Bearer Token', type: 'password', default: '', help: '支持 ${ENV:VAR}；留空保持已存令牌不变' },
    { key: 'apiKey', label: 'API Key', type: 'password', default: '', help: '支持 ${ENV:VAR}；留空保持已存密钥不变' },
    {
      key: 'apiKeyIn',
      label: 'API Key 传递位置',
      type: 'select',
      default: 'header',
      options: [
        { value: 'header', label: 'HTTP Header' },
        { value: 'query', label: 'URL Query 参数' },
      ],
    },
    { key: 'apiKeyName', label: 'API Key 参数名', type: 'text', default: 'X-API-Key' },
    { key: 'loginUrl', label: '登录换票接口 (Login URL / Path)', type: 'text', default: '', help: '如 /api/auth/login 或完整 URL' },
    {
      key: 'loginMethod',
      label: '登录请求方法',
      type: 'select',
      default: 'POST',
      options: [
        { value: 'POST', label: 'POST' },
        { value: 'GET', label: 'GET' },
      ],
    },
    { key: 'loginBody', label: '登录请求体模板（可选）', type: 'text', default: '', help: '支持 {{username}} 与 {{password}}；留空默认发送 {"username":...,"password":...}' },
    { key: 'loginTokenPath', label: 'Token 提取路径 (JSONPath)', type: 'text', default: '$.token', help: '如 $.data.accessToken' },
    { key: 'tokenHeader', label: 'Token 携带请求头', type: 'text', default: 'Authorization' },
    { key: 'tokenPrefix', label: 'Token 前缀', type: 'text', default: 'Bearer ', help: '如 "Bearer "（无前缀可留空）' },
    { key: 'tokenTtlSec', label: 'Token 缓存时长 (秒)', type: 'number', min: 30, max: 86400, default: 3300 },
    { key: 'ingestToken', label: 'Webhook 入站鉴权 Token', type: 'password', default: '', help: '设备推送时须带 Authorization: Bearer 或 X-API-Key；留空则保持已存值' },
    { key: 'timestampPath', label: '业务时间戳路径（可选）', type: 'text', default: '', help: '如 $.timestamp（自动识别 ISO8601 / Unix 秒 / 毫秒）' },
    { key: 'staleTimeoutSec', label: '数据过期 / 心跳超时 (秒)', type: 'number', min: 0, max: 86400, default: 0, help: '0 表示不检查；轮询超时标 Uncertain，Webhook 超时标离线' },
    { key: 'timeoutSec', label: '单次请求超时 (秒)', type: 'number', min: 1, max: 30, default: 5 },
    {
      key: 'sslMode',
      label: 'HTTPS / TLS 模式',
      type: 'select',
      default: 'disable',
      options: [
        { value: 'disable', label: 'disable（默认 / HTTP）' },
        { value: 'skip-verify', label: 'skip-verify（HTTPS 跳过自签证书校验）' },
        { value: 'require', label: 'require（HTTPS 校验 CA 证书）' },
        { value: 'verify-full', label: 'verify-full（严格校验证书链与主机名）' },
      ],
    },
    { key: 'tlsCaPath', label: '自定义 CA 证书路径（可选）', type: 'text', default: '', help: 'PEM CA 根证书文件路径' },
    { key: 'tlsServerName', label: 'TLS 证书主机名 / SNI（可选）', type: 'text', default: '' },
    { key: 'recordsPath', label: '多条记录数组路径（可选）', type: 'text', default: '', help: '若接口返回记录数组（如 $.items），配置后逐条发布防漏数' },
    { key: 'cursorPath', label: '分页 / 增量游标路径（可选）', type: 'text', default: '', help: '如 $.nextCursor 或记录内 id；配合 endpoint/body 中的 {{cursor}} 持久化续采' },
    { key: 'maxPages', label: '单轮最多翻页数 (Max Pages)', type: 'number', min: 1, max: 10, default: 1, help: '有新游标时单轮最多连续翻页拉取次数（1~10）' },
    { key: 'writeEnabled', label: '启用受控参数化反写（仅管理员）', type: 'boolean', default: false },
    {
      key: 'writeMethod',
      label: '反写 HTTP 方法',
      type: 'select',
      default: 'POST',
      options: [
        { value: 'POST', label: 'POST' },
        { value: 'PUT', label: 'PUT' },
        { value: 'PATCH', label: 'PATCH' },
      ],
    },
    { key: 'writeEndpoint', label: '反写接口路径 (Write Endpoint)', type: 'text', default: '' },
    { key: 'writeBodyTemplate', label: '反写 JSON 模板', type: 'text', default: '' },
  ],
};

/** 取协议参数 schema（未定义协议返回空数组，向后兼容） */
export function getParamSchema(protocol: Protocol): ParamField[] {
  return PROTOCOL_PARAM_SCHEMAS[protocol] ?? [];
}

/**
 * 按协议参数 schema 校验通道 params（FR-M2-05 导入校验 / 通道保存共用）。
 */
export function validateChannelParams(
  protocol: Protocol,
  params: Record<string, unknown>,
  lang: 'zh' | 'en' = 'zh',
): { ok: boolean; errors: string[] } {
  const errors: string[] = [];
  const pick = (zhMsg: string, enMsg: string): string => (lang === 'en' ? enMsg : zhMsg);
  const schema = getParamSchema(protocol);
  for (const field of schema) {
    const v = params[field.key];
    const hasSavedSecret = field.type === 'password' && params[`${field.key}Set`] === true;
    if (field.required && !hasSavedSecret && (v === undefined || v === null || v === '')) {
      errors.push(`${field.label}: ${pick('必填', 'required')}`);
      continue;
    }
    if (v === undefined || v === null || v === '') continue;
    if (field.type === 'number') {
      const n = Number(v);
      if (Number.isNaN(n)) errors.push(`${field.label}: ${pick(`须为数字（当前 ${String(v)}）`, `must be a number (got ${String(v)})`)}`);
      else {
        if (field.min !== undefined && n < field.min) errors.push(`${field.label}: ${pick(`不得小于 ${field.min}`, `must be >= ${field.min}`)}`);
        if (field.max !== undefined && n > field.max) errors.push(`${field.label}: ${pick(`不得大于 ${field.max}`, `must be <= ${field.max}`)}`);
      }
    } else if (field.type === 'select' && field.options && !field.options.some((o) => o.value === String(v))) {
      errors.push(`${field.label}: ${pick(`非法选项 ${String(v)}（可选 ${field.options.map((o) => o.value).join('/')}）`, `invalid option ${String(v)} (allowed: ${field.options.map((o) => o.value).join('/')})`)}`);
    } else if (field.type === 'boolean' && typeof v !== 'boolean') {
      errors.push(`${field.label}: ${pick('须为布尔值', 'must be a boolean')}`);
    }
  }
  return { ok: errors.length === 0, errors };
}
