# Factory Bridge

[![CI](https://github.com/troubleduxj/IotConnector/actions/workflows/ci.yml/badge.svg)](https://github.com/troubleduxj/IotConnector/actions/workflows/ci.yml)
[![License: PolyForm Noncommercial 1.0.0](https://img.shields.io/badge/license-PolyForm%20Noncommercial%201.0.0-blue)](LICENSE)

Factory Bridge 是一套工业物联网（IIoT）边缘网关：基于纯 Go（`CGO_ENABLED=0`）编写的单可执行文件网关，负责采集 PLC、仪表、楼宇设备、关系型数据库与 HTTP 接口数据，多活写入多款时序库、上报北向 MQTT / Sparkplug B，并通过标准 **MCP（Model Context Protocol）** 向外部 AI Agent 安全开放产线观测、排障与受控控制能力；配套现代亮/暗双模式 Web 控制台，提供设备建模、点表模板库、实时监控、历史分析、只读库探查、告警、配方、边缘脚本与 AI 接入治理。

> **许可**：本项目仅允许个人、学习、研究等**非商业用途**，禁止商用。详见 [许可协议](#许可协议)。

---

## 功能

- **12 种南向协议（纯 Go 原生驱动，零 CGO）**：
  - 工业控制与仪表：Siemens S7、**Modbus TCP / RTU over TCP**（CRC-16 适配串口服务器 RS-485 仪表）、Mitsubishi MELSEC、Omron FINS、EtherNet/IP（Rockwell）、MQTT、SNMP、BACnet/IP、IEC 60870-5-104。
  - **OPC UA 工业增强**：支持 Subscription 推送与轮询双模式、`GetEndpoints` 自动发现、`SignAndEncrypt` 安全信道与客户端 X.509 证书自动签发/下载、地址空间节点树懒加载浏览及勾选一键批量建点。
  - **SQL / RDB 只读采集**：支持 MySQL、PostgreSQL、SQL Server、SQLite 四引擎只读查询、表结构探查与高水位游标断点续采。
  - **HTTP / REST API 采集**：支持主动轮询与被动 Webhook 推流接入、Basic / Bearer / API Key / OAuth2 鉴权、JSONPath 字段提取、游标分页与实时联调探测。
- **设备点表模板库与批量工程**：内置 **8 套工业标品模板**（三相电表、变频器、温湿度压差、S7-1500、OPC UA CNC、MELSEC、BACnet AHU、HTTP 状态接口）并支持自定义模板管理、JSON 导入导出与通道逆向「存为模板」；支持 `{{db}}`/`{{prefix}}` 占位符变量替换与多协议寄存器地址偏移；位号支持 RFC-4180 CSV 导入向导及原子级批量新建、多选批量编辑与批量删除。
- **多时序库多活存储与只读探查**：插件化支持 **TDengine、InfluxDB v2、Apache IoTDB、内置 SQLite** 四引擎并存多活写入，按数据源隔离的离线 Outbox 断线续传、通道/规则定向路由、主查询源切换与留存策略热调整；内置 **4 层只读 SQL / Flux 安全查询探查器**（防注释绕过、防多语句注入、敏感表隔离、超时与行数硬限，支持导出 CSV）。
- **工业级 MCP 协议（AI Agent 接入）**：内置纯 Go 零新增依赖 MCP Server（`2025-03-26`），同时提供 **远程 Streamable HTTP（`/mcp`）** 与 **本地 `stdio` 桥接（`factorybridge mcp`）**；开放 **16 个分级工具**（10 只读观测 + 3 运维排障 + 3 默认隐藏的受控写）、**5 个 Resources** 与 **3 个工业排障 Prompts**；支持在控制台签发/吊销按角色限权的 **独立 Agent API Key**（仅存 SHA-256 哈希，最高限 `engineer`），并对写操作实施「总开关 + 通道/位号白名单 + `engMin`/`engMax` 工程量程硬拦截 + `mcp:<actor>` 独立审计」防护。
- **采集调度与位号质量**：按通道周期错峰调度、一键重均衡、每通道实时收发帧/明文追踪/平均周期延迟统计；单点读失败仅标记该位号 `Bad`，不拖垮整条通道；修改配置只热重载受影响通道。
- **历史查询**：多位号同屏对比、跨数据源切换、原始值与归一化刻度、统计包络（最小、最大、均值、标准差），导出 PNG、SVG、CSV。
- **告警与通知**：高限、低限、偏差、变化率四类规则、重复抑制与风暴限流、确认机制；支持 Webhook、钉钉、企业微信、邮件通知。
- **北向 MQTT / Sparkplug B 与设备影子**：NBIRTH、DBIRTH、DDATA、NDEATH 离线队列续传，支持自定义企业 CA 与 mTLS 双向认证；设备影子同步跟踪 `reported` 与 `desired` 偏差。
- **配方与边缘脚本**：工艺配方版本管理与一键下发追溯；边缘脚本基于 goja 在隔离子进程运行（1 秒超时、64 MB 内存上限、连续失败自动停用），控制台内置 **CodeMirror 6** 语法高亮与实时位号自动补全编辑器。
- **工业级安全与可运维性**：四级 RBAC（`viewer` / `operator` / `engineer` / `admin`，124 条路由全矩阵校验）、**AES-256-GCM 静态密钥加密**（`FB_MASTER_KEY` / `<dataDir>/master.key`）、全写入口 `engMin`/`engMax` 硬校验、**TLS 证书零停机热重载与到期指标**、严格 CSP（`script-src 'self'` 零违规）、亮/暗双模式与 100% 中英双语控制台、只写不读密钥脱敏、一次性 WS 票据、登录失败锁定、非回环强制 HTTPS、客户端网段白名单、配置版本回滚、OpenAPI 3.0.3 自动生成、全量审计日志及 `doctor`/`backup`/`restore`/`healthcheck` 运维 CLI。

---

## 架构

```
现场设备 / 上游系统（PLC · 仪表 · CNC · 楼宇 · 电力 · RDB · REST API）
   │  S7 · Modbus · MELSEC · FINS · EIP · OPC UA · MQTT · SNMP · BACnet · IEC104 · SQL/RDB · HTTP
   ▼
┌────────────────────────────── factorybridge（纯 Go 单文件网关）──────────────────────────────┐
│  采集引擎（12 协议驱动、Subscription/轮询双模、位号质量、抓包与明文追踪）                        │
│     │                                                                                        │
│     ├─▶ 实时推送（WebSocket 100ms 批量合并）───────────▶ Web 控制台（同端口严格 CSP 托管）     │
│     ├─▶ 多时序库多活管道（TDengine / InfluxDB v2 / IoTDB / SQLite，独立 Outbox + 只读探查）    │
│     ├─▶ 告警中心 → 通知渠道（Webhook / 钉钉 / 企微 / 邮件）                                    │
│     ├─▶ 存储任务、边缘脚本（隔离子进程）、配方下发、设备点表模板库                              │
│     ├─▶ 北向 MQTT / Sparkplug B（离线排队）与设备影子                                          │
│     └─▶ 工业 MCP Server（/mcp Streamable HTTP + factorybridge mcp stdio）────▶ 外部 AI Agent  │
│            └─ 独立 Agent API Key（SHA-256）· 角色裁剪 · 默认只读 · 写白名单与量程围栏          │
│                                                                                              │
│  状态库 gateway.db（SQLite WAL）：用户、会话、Agent Key、配置版本、历史、告警、审计、Outbox    │
└──────────────────────────────────────────────────────────────────────────────────────────────┘
```

### 目录结构

| 目录 | 内容 |
|---|---|
| `apps/gateway-go` | Go 网关：`cmd/factorybridge`（含 `run`/`mcp`/`user`/`service` 等子命令）与 `internal/`（`acquisition`/`api`/`mcp`/`storage`/`northbound`/`auth`/`db` 等） |
| `apps/console` | Web 控制台：React 19、TypeScript、Vite、Tailwind CSS 4、CodeMirror 6、Recharts、Zustand |
| `tools/sim` | Modbus TCP 与 IEC 104 模拟器（开发与测试用） |
| `e2e` | Playwright 端到端测试套件（核心链路、数据库探查与暗色主题、协议与批量点位、模板库、MCP 接入） |
| `deploy` | 部署手册、Docker 镜像、systemd 参考单元、运行参数配置示例 |
| `docs` | 安全验收清单、评审任务记录、需求与设计文档 |
| `scripts` | 本地 CI 门禁（`ci-local.mjs`）、免 Docker 本机 E2E（`e2e-local.mjs`）、发布打包、压测与故障矩阵脚本 |

---

## 快速开始

### 环境要求

- Go 1.26 或更高
- Node.js 22 与 pnpm 10
- （可选）Docker：运行 TDengine / InfluxDB v2 / IoTDB、协议模拟器、容器化 E2E 测试

### 本地开发

```bash
pnpm install
pnpm dev:gateway        # Go 网关，开发模式，http://127.0.0.1:18080（只监听回环地址）
pnpm dev                # 控制台开发服务器，http://localhost:3000
```

开发模式会自动创建开发账号 `dev`，口令打印在网关日志里；也可以设 `FB_DEV_PASSWORD` 指定。浏览器打开 `http://localhost:3000` 登录。

### 启动模拟器（可选）

```bash
pnpm --filter @iotconnector/sim modbus-sim    # Modbus TCP，默认 127.0.0.1:15020
pnpm --filter @iotconnector/sim iec104-sim    # IEC 104，默认 :2404
```

其余协议可用 [ProtoForge](https://hub.docker.com/r/suoten/protoforge) 模拟，用法见 [deploy/README.md](deploy/README.md) 的"模拟器"一节。

### 启用外部时序存储（可选）

控制台「数据库」页支持在线动态新增并热切换 **TDengine**、**InfluxDB v2** 与 **Apache IoTDB**（内置本地 SQLite 开箱即用），也可通过环境变量引导默认 TDengine：

```bash
docker run -d --name tdengine -p 16041:6041 tdengine/tdengine:3.3.6.13
FB_TDENGINE_URL=http://127.0.0.1:16041 FB_TDENGINE_PASSWORD=<口令> pnpm dev:gateway
```

设置了 `FB_TDENGINE_URL` 时必须同时提供口令，网关不使用内置默认口令。首次连接会自动建库建表。

---

## AI Agent（MCP）快速接入

1. 在控制台进入 **系统配置 → AI / MCP 接入**，为外部 Agent 签发一个专用 **Agent API Key**（如 `viewer` 只读角色，前缀 `fbk_`）。
2. 按客户端类型复制对应配置即可直接调用 `get_gateway_health`、`list_channels`、`read_live_values`、`query_tag_history`、`list_alarms` 等工具：

**方式一：远程 Streamable HTTP（Antigravity / Dify / Cursor 等）**

```json
{
  "mcpServers": {
    "factorybridge": {
      "url": "http://127.0.0.1:18080/mcp",
      "headers": {
        "Authorization": "Bearer fbk_<your-agent-api-key>"
      }
    }
  }
}
```

**方式二：本地 stdio 桥接（Claude Desktop / Codex 等）**

```json
{
  "mcpServers": {
    "factorybridge": {
      "command": "factorybridge",
      "args": ["mcp", "--url", "http://127.0.0.1:18080/mcp"],
      "env": {
        "FB_MCP_TOKEN": "fbk_<your-agent-api-key>"
      }
    }
  }
}
```

> 出厂默认**严格只读**（`allowWriteTools: false`），写操作工具（`ack_alarm`、`write_tag_value`、`apply_device_template`）默认完全隐藏并硬拒绝；仅在管理员显式启用并配置通道/位号白名单与工程量程围栏后开放。

---

## 部署

发布包是单个零 CGO 可执行文件加控制台静态文件，网关在同一端口托管控制台与 `/mcp` 端点。

```bash
pnpm release                     # 产出 dist/release/<版本>/ 下的 Windows 与 Linux 包
factorybridge user create --name admin --role admin --data-dir <数据目录>    # 系统没有默认账号
factorybridge service install --data-dir <数据目录> -- --host 0.0.0.0 --allow-cidr 10.0.0.0/8
factorybridge service start
```

- Windows 注册为系统服务，以虚拟账号运行，数据目录只对 SYSTEM、Administrators 和服务账号开放。
- Linux 注册为 systemd 服务，以专用系统账号运行，并启用 systemd 的沙箱选项。
- 监听非回环地址时强制 HTTPS，未提供证书则自动生成自签名证书。

完整步骤、升级、备份恢复、回滚和排错见 **[deploy/README.md](deploy/README.md)**；上线前请对照 **[docs/SECURITY_ACCEPTANCE.md](docs/SECURITY_ACCEPTANCE.md)** 逐项验收。

### Docker Compose 演示栈

`docker-compose.yml` 一次起网关、TDengine、ProtoForge 和 IEC 104 模拟器，仅用于演示和联调，端口只绑定在 127.0.0.1。用法见文件开头的注释。

---

## 命令行

```
factorybridge run         前台运行网关
factorybridge mcp         启动本地 stdio ↔ 网关 /mcp 的 MCP 协议桥接（供桌面 AI Agent 调用）
factorybridge doctor      现场环境与上线前自检（权限、静态加密、SQLite 完整性、TLS 证书与端口）
factorybridge backup      在线一致热备份（SQLite VACUUM INTO + 配置 + master.key + TLS + SHA256SUMS）
factorybridge restore     校验 SHA256SUMS 并从备份归档恢复数据目录
factorybridge healthcheck 探测 /api/health 健康状态（distroless Docker 镜像内置 HEALTHCHECK）
factorybridge service     安装、卸载、启停系统服务（Windows 服务或 systemd）
factorybridge user        管理用户（create / list / passwd / role / unlock / disable / enable / delete）
factorybridge config      查看、导出与回滚配置版本（list / export / rollback）
factorybridge migrate     把旧 JSON 状态文件导入 gateway.db
factorybridge version     显示版本、提交号与构建时间
```

每个命令加 `-h` 查看参数。退出码：0 成功，1 运行错误，2 参数错误，3 配置错误。

## 配置

运行参数的优先级：命令行参数 > 环境变量 > 配置文件 > 默认值。

- **环境变量**：统一用 `FB_` 前缀，例如 `FB_PORT`、`FB_DATA_DIR`、`FB_TDENGINE_URL`、`FB_MCP_URL`、`FB_MCP_TOKEN`。完整列表见 [.env.example](.env.example)。旧名 `GATEWAY_GO_*`、`TDENGINE_*` 本版本仍可用，启动时会提示弃用。
- **配置文件**：`factorybridge run --config <文件>`，YAML 格式，示例见 [deploy/factorybridge.example.yaml](deploy/factorybridge.example.yaml)。口令、令牌和开发模式只能用环境变量设置。
- **采集配置**（通道、位号、模板、多数据源、告警、脚本、MCP 策略等）通过控制台或 API 修改，保存在数据目录的 `gateway.db` 中，`config.json` 是同步写出的镜像；Agent API Key 哈希独立保存于 `gateway.db`，不写入 `config.json`。

## API

- 所有 REST 接口可通过 `/api/v1/...` 访问，与 `/api/...` 等价；错误统一返回 `{"ok": false, "error": "<说明>", "code": "<代码>"}`。
- 完整 **OpenAPI 3.0.3** 规范文档可在控制台「系统配置」下载，或请求 `GET /api/system/openapi.json`。
- MCP Streamable HTTP 端点挂载于 `POST / GET / DELETE /mcp`，严格遵循 JSON-RPC 2.0 报文格式。

---

## 开发与测试

```bash
node scripts/ci-local.mjs --quick    # 本地门禁：类型检查、Vitest、go vet、go test、go build
node scripts/e2e-local.mjs           # 免 Docker 本机全量 Playwright E2E（自动构包、隔离启动、测完回收）
pnpm test                            # 控制台单元测试（Vitest）
cd apps/gateway-go && go test ./...  # 网关单元测试（含 124 路由 RBAC 矩阵、OpenAPI 与 MCP 协议测试）
pnpm e2e:docker                      # 容器化端到端测试，见下
```

### 端到端测试

- **免 Docker 本机一键 E2E（推荐日常开发）**：
  ```bash
  node scripts/e2e-local.mjs          # 等价于 pnpm run e2e:local，自动校验零 CSP / 零 Console Error
  ```
- **容器化 E2E**：
  ```bash
  pnpm e2e:docker                 # 构建 linux 发布包 → 容器里起网关与 IEC 104 模拟器 → Playwright 跑测试 → 拆除
  pnpm e2e:docker --skip-build    # 复用 dist/release 里最新的 linux/amd64 包
  pnpm e2e:docker --keep          # 测试后保留测试栈便于排查（docker compose -p fbe2e down -v 清理）
  ```

针对本机已运行的网关（使用系统 Edge）：`E2E_BASE_URL=http://127.0.0.1:18080 E2E_USER=<用户> E2E_PASSWORD=<口令> pnpm e2e`。失败时的 HTML 报告、截图和 trace 在 `.tmp/e2e-report/`。

### 持续集成

[GitHub Actions](https://github.com/troubleduxj/IotConnector/actions) 在每次推送到 `main` 和每个 Pull Request 上运行两个任务：

- `build`：类型检查、控制台测试与构建、`go vet`、`go test -race`、构建网关。
- `e2e`：运行 `pnpm e2e:docker`，失败时上传测试报告。

---

## 技术栈

| 部分 | 选型 |
|---|---|
| 网关 | Go 1.26（`CGO_ENABLED=0`）；SQLite（`modernc.org/sqlite` 纯 Go）；纯 Go `internal/mcp`；goja（边缘脚本）；gos7、gopcua、gosnmp、paho.mqtt、mysql、pgx、go-mssqldb 等协议/驱动库 |
| 控制台 | React 19、TypeScript、Vite、Tailwind CSS 4、CodeMirror 6、Recharts、Zustand |
| 时序库 | 多引擎插件化：TDengine 3.3、InfluxDB v2、Apache IoTDB REST v2、内置 SQLite |
| 测试 | Go testing、Vitest、Playwright |

---

## 许可协议

本项目采用 **[PolyForm Noncommercial License 1.0.0](LICENSE)**。

- ✅ 允许：个人使用、学习、研究、试验，以及慈善机构、教育机构、公共研究机构、政府机构等非营利组织使用；可以修改和分发，分发时须附带许可协议与 [NOTICE](NOTICE) 中的版权声明。
- ❌ 禁止：任何商业用途，包括在企业生产环境中部署、作为产品或服务的一部分对外提供、用于营利目的的项目。

如需商业授权，请在 [Issues](https://github.com/troubleduxj/IotConnector/issues) 中联系版权人。

> 本协议禁止商用，因此不属于 OSI 认可的"开源许可证"，更准确的说法是"源码公开"。以上中文说明仅供理解，具体权利义务以英文原文 [LICENSE](LICENSE) 为准。

Copyright © 2026 troubleduxj. 第三方依赖遵循各自的许可协议。
