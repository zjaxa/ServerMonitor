# ServerMonitor 服务器与运营商流量监控系统设计文档

- **日期**：2026-12-30
- **规模判定**：完整项目（Project）
- **状态**：已确认（Approved）

---

## 1. 项目意图与背景（Intent & Why）

维护分散在不同云厂商与 VPS 运营商（当前为 **RackNerd** 与 **腾讯云**）的服务器时，仅靠传统主机探针存在两个痛点：

1. **计费口径割裂**：服务器内部网卡统计（`/proc/net/dev`）会在重启后归零，且与运营商计费规则（双向计数 vs 仅计出流量、自然月 vs 购买日重置、流量包配额）不一致；查看真实剩余流量仍不得不逐个登录 `ctrl.racknerd.com` 和腾讯云控制台。
2. **数据分散且缺乏及时预警**：运营商面板往往只给有限视角（例如 RackNerd KVM 面板无法自动读取磁盘占用，也不主动发带宽异常通知），需要一个统一入口同时看到“服务器真实运行状态”和“运营商权威流量配额/速率曲线”，并在**机器离线、流量快耗尽、带宽异常飙升**时第一时间通过邮件提醒。

本系统通过**双源融合架构**（轻量级本机 Agent 实时采集 + 各运营商只读 API 定时拉取）解决上述问题，把主机常规监控与运营商计费流量监控原生整合在一个自托管面板中。

---

## 2. 目标、非目标与反目标

### 2.1 目标（Goals）
- **统一监控看板**：在一个 Web 面板里查看所有服务器的在线状态、CPU、内存、磁盘、负载、实时网速，以及运营商口径的流量配额进度条（已用/总量/剩余/百分比）、累计流量趋势图（Bandwidth Graph）与速率曲线（Transfer Rate）。
- **首批支持两家运营商 API 对接**：
  - **RackNerd**：通过 `ctrl.racknerd.com`（SolusVM 兼容客户端 API）拉取单机官方流量配额及已用/剩余统计。
  - **腾讯云**：通过官方只读 API 接入**轻量应用服务器（Lighthouse）**流量包与云监控带宽曲线，以及**云服务器（CVM）**外网带宽与流量监控曲线。
- **可扩展的运营商插件层**：通过统一的 Provider Adapter 接口抽象运营商采集逻辑，后续扩展新运营商无需修改核心存储、告警与前端展示结构。
- **三类核心主动告警**：支持**服务器离线**、**流量配额即将耗尽**（多级阈值 + 周期重置自动解除）、**带宽异常飙升**（持续阈值/突增检测 + 冷却防抖）告警及恢复通知。
- **邮件优先的可扩展通知体系**：v1 完整实现 **Email (SMTP)** 通知渠道；同时在架构与数据结构上保留统一 `Notifier` 接口，为后续快速扩展 Telegram、企业微信、飞书、钉钉、Webhook 预留完整接入位。
- **极低资源占用与极简部署**：控制端单二进制 / 单 Docker 容器 + 嵌入式 SQLite；被控端静态编译零依赖 Agent，能无痛运行在 `1GB 内存 / Ubuntu 18.04` 等老旧低配 VPS 上。

### 2.2 非目标（Non-Goals，v1 明确不做）
- **远程控制与运维操作**：不做开机、关机、重启、重装系统、超流自动关机、Web SSH 终端（v1 严格保持只读监控定位）。
- **网页模拟登录爬虫**：不做无头浏览器模拟登录、验证码处理或 Cookie 保活（RackNerd 与腾讯云均有官方 API）。
- **多租户与企业级 APM**：不做多用户 RBAC 权限体系、应用链路追踪、日志集中检索或数据库/中间件深度指标采集。
- **自定义查询语言**：不做类似 PromQL 的自由查询编辑器，以开箱即用的固定维度图表为主。

### 2.3 反目标（Anti-Goals，出现即视为设计失败）
- **被控端过重**：如果 Agent 需要安装 Python/Node 运行时、依赖特定 glibc 版本导致 Ubuntu 18.04 跑不起来，或常驻内存超过 30 MB，则视为失败。
- **告警风暴或误报**：如果跨国链路瞬时丢包就发离线邮件，或流量超过 80% 后每 5 分钟重复发一封邮件，则视为失败。
- **密钥泄露风险**：如果 RackNerd API Key/Hash（在 SolusVM 侧拥有较高权限）或腾讯云 SecretKey 明文落库、出现在日志或直接回传给前端页面，则视为失败。
- **双源口径混淆**：如果不加区分地拿本机网卡累计值伪装成运营商剩余流量，导致用户误判账单与停机风险，则视为失败。

---

## 3. 方案选型与决策（Approaches）

在确定需求后，我们对比了三种截然不同的技术路线：

| 方案 | 核心架构 | 主要优势 | 主要代价 |
| :--- | :--- | :--- | :--- |
| **方案一：自研轻量一体化系统**（**已选定**） | Go 单二进制控制端 + 静态编译推送式 Go Agent + 嵌入式 SQLite + 定制 Web UI | 极轻（Agent ~10MB、无依赖，契合 1GB/Ubuntu 18.04 VPS）；主动推送无需被控端开端口；主机状态与运营商流量原生融合在一个界面里；单容器零运维部署 | 需从零实现控制端、Agent、告警引擎与前端页面 |
| **方案二：开源监控栈 + 自研 Provider Exporter** | Node Exporter + 自研运营商 Exporter + Prometheus + Grafana + Alertmanager | 无需写前端与基础采集，PromQL 与告警生态成熟 | 控制端整套组件吃内存（几百 MB~1GB+）；Pull 模式跨网拓扑复杂；加机器/配密钥靠改配置文件重载，不如 Web 后台顺手 |
| **方案三：无 Agent 混合方案** | 控制端定时 SSH 登录各 VPS 采集 + 运营商 API + 自研 Web UI | 被控端零安装、零侵入 | SSH 轮询粒度粗（30~60s），难以精准捕捉带宽突增；跨国 SSH 抖动易误报离线；控制端集中持有全部 SSH 登录私钥，安全面更大 |

**最终决策**：用户明确选择 **方案一**，并确定通知渠道**优先实现发邮件（SMTP），同时保留其他通知渠道的扩展接口**。

---

## 4. 关键约束（Constraints）

1. **低配老系统兼容**：用户现有机器包含 `Ubuntu 18.04 64-bit / 1GB RAM / 25GB Disk` 的 RackNerd KVM VPS。Agent 必须使用 `CGO_ENABLED=0` 静态编译（提供 `linux/amd64` 与 `linux/arm64`），零外部运行时依赖，常驻 RSS 目标 `< 15 MB`。
2. **被控端零入站端口**：Agent 仅发起出站 HTTPS/WSS 连接，避免在每台 VPS 上额外开放防火墙端口或配置内网穿透。
3. **RackNerd API 特性**：
   - 凭据（`API Key` + `API Hash` + 面板 URL，默认 `https://ctrl.racknerd.com`）为**单机粒度**（每台 VPS 独立生成，在控制面板左侧 `API` 菜单获取）。
   - SolusVM 兼容客户端接口 `/api/client/command.php`（`action=info&bw=true`）返回 XML 片段，其中 `<bw>total,used,free,percentage</bw>` 为字节数与百分比；**不提供历史时序点**。因此：
     - 官方流量配额卡片（如 `85% · 1.65 TB / 1.95 TB`）在首次同步后立即可见；
     - 累计流量趋势图（Bandwidth Graph）从系统接入起通过定时采样持续累积绘制；
     - 实时传输速率图（Transfer Rate，Mbps）由本机 Agent 实时采集绘制（精度高于运营商粗采样）。
   - RackNerd 的 SolusVM API 凭据本身具有重启/关机权限（供应商侧无法细化为只读），因此系统侧必须严格加密存储、绝不调用写操作接口。
   - RackNerd KVM 面板无法自动读取磁盘使用率，磁盘指标完全依赖本机 Agent 采集。
4. **腾讯云 API 特性**：
   - 凭据（`SecretId` + `SecretKey`）为**账号粒度**，支持单套密钥按地域自动发现或绑定多台轻量应用服务器（Lighthouse）与云服务器（CVM）。
   - 强烈引导用户创建**最小权限只读 CAM 子账号**（仅授予 `lighthouse:DescribeInstances`、`lighthouse:DescribeInstancesTrafficPackages`、`cvm:DescribeInstances`、`monitor:GetMonitorData`）。
   - 轻量应用服务器提供月流量包配额（出流量计费）及周期起止时间；云监控 `GetMonitorData`（`QCE/LIGHTHOUSE` 与 `QCE/CVM`）可回溯近期历史带宽时序曲线，接入时即可补齐最近一段时间的历史图表。
   - 对于按固定带宽计费或按小时后付费流量的 CVM（无官方月流量包上限），系统应明确标注计费模式，并允许用户可选配置“自定义月流量预算上限”用于告警，而非伪造官方配额。
5. **时间与时区**：后端存储与传输统一采用 UTC 时间戳（Unix 秒/毫秒），Web 界面与告警邮件统一按用户配置的展示时区渲染（默认 `Asia/Shanghai`，可在设置中修改）。

---

## 5. 系统架构与核心设计

### 5.1 总体架构

```text
+----------------------------------+        +----------------------------------+
|   VPS (RackNerd / 腾讯云 / 其他)   |        |       运营商官方 API (只读拉取)      |
|  +----------------------------+  |        |  - RackNerd ctrl SolusVM API     |
|  | servermonitor-agent (Go)   |  |        |  - 腾讯云 Lighthouse / CVM API    |
|  | /proc + statfs -> 5s push  |  |        |  - 腾讯云 Cloud Monitor API       |
|  +-------------+--------------+  |        +-----------------+----------------+
+----------------|-----------------+                          |
                 | Outbound WSS / HTTPS POST                  | Scheduled Pull (5m)
                 v                                            v
+------------------------------------------------------------------------------+
|                    servermonitor-server (Go 单二进制 / Docker)                 |
|  +--------------------+  +-----------------------+  +---------------------+  |
|  | Agent Ingestion Hub|  | Provider Poller &     |  | Alert Engine        |  |
|  | (心跳/实时指标接收)  |  | Adapter Registry      |  | (离线/配额/突增状态机)|  |
|  +---------+----------+  +-----------+-----------+  +----------+----------+  |
|            |                         |                         |             |
|            +------------+------------+                         v             |
|                         v                           +---------------------+  |
|           +---------------------------+             | Notifier Registry   |  |
|           |  SQLite (WAL + 自动降采样)  |             | - Email/SMTP (v1)   |  |
|           +-------------+-------------+             | - Telegram/企微/飞书/ |  |
|                         |                           |   钉钉/Webhook (预留)|  |
|                         v                           +---------------------+  |
|           +---------------------------+                                      |
|           | REST + WS API & Embedded  |  <---- 浏览器访问 (管理员登录鉴权)     |
|           | Web UI (React + ECharts)  |                                      |
|           +---------------------------+                                      |
+------------------------------------------------------------------------------+
```

### 5.2 数据模型与双源解耦设计

将「逻辑服务器」「运营商账号」「运营商实例绑定」解耦，使单台服务器灵活支持三种工作模式：
1. **完整双源模式**（默认推荐）：安装 Agent + 绑定运营商资源，同时拥有实时主机监控与官方计费流量。
2. **仅主机模式**：仅装 Agent（例如未接入运营商 API 的机器），正常监控状态与本机速率。
3. **仅运营商模式**：仅绑定 RackNerd / 腾讯云资源（尚未装 Agent），即可先看到官方流量配额、腾讯云历史带宽与流量配额告警。

核心实体表（SQLite，WAL 模式）：

| 表名 | 核心职责 | 关键字段（示意） |
| :--- | :--- | :--- |
| `users` | 管理员账号 | `id`, `username`, `password_hash`, `created_at` |
| `servers` | 逻辑服务器台账 | `id`, `name`, `group_tag`, `display_ip`, `region`, `notes`, `agent_token_hash`, `agent_status` (`never_connected`/`online`/`offline`), `last_heartbeat_at`, `meta_json` (OS/Kernel/CPU核数/总内存/总磁盘/网卡名) |
| `provider_accounts` | 运营商凭据（支持账号级与单机级） | `id`, `provider_type` (`racknerd_solusvm` / `tencent_cloud`), `name`, `credentials_enc` (AES-256-GCM 密文), `config_json` (如面板 URL、扫描地域), `enabled` |
| `provider_bindings` | 服务器 ↔ 运营商实例映射 | `id`, `server_id`, `account_id`, `resource_type` (`solusvm_vps` / `tc_lighthouse` / `tc_cvm`), `external_id` (如 `lhins-xxx` / `ins-xxx` / `vserverid`), `region`, `billing_mode`, `custom_monthly_quota_bytes` (可选), `poll_interval_sec`, `last_sync_at`, `last_sync_status`, `last_sync_error` |
| `agent_metrics_raw` | Agent 原始实时点 | `server_id`, `ts`, `cpu_pct`, `mem_used_bytes`, `mem_total_bytes`, `disk_used_bytes`, `disk_total_bytes`, `load1`, `rx_bps`, `tx_bps`, `uptime_sec` |
| `agent_metrics_rollup` | 降采样聚合时序表 | `server_id`, `granularity` (`1m`/`5m`/`1h`), `ts`, `cpu_avg`, `cpu_max`, `mem_pct_avg`, `disk_pct_avg`, `rx_bps_avg`, `rx_bps_max`, `tx_bps_avg`, `tx_bps_max` |
| `provider_traffic_snapshots` | 运营商官方流量配额快照 | `server_id`, `binding_id`, `ts`, `total_bytes`, `used_bytes`, `free_bytes`, `used_pct`, `billing_direction` (`both`/`outbound`), `cycle_start_at`, `cycle_end_at`, `cycle_key` |
| `provider_bandwidth_points` | 运营商云监控带宽时序点 | `server_id`, `binding_id`, `ts`, `rx_bps`, `tx_bps`, `source` (`tc_monitor` 等) |
| `alert_rules` | 告警规则（支持全局默认 + 单机覆盖） | `id`, `server_id` (NULL 表示全局默认), `rule_type` (`offline` / `traffic_quota` / `bandwidth_spike` / `provider_sync_error`), `enabled`, `params_json`, `channel_ids_json` |
| `alert_states` | 告警状态机与防抖记录 | `rule_id`, `server_id`, `sub_key` (如配额档位 `80`/`90`/`95` + `cycle_key`), `state` (`ok`/`pending`/`firing`), `pending_since`, `fired_at`, `last_notified_at`, `resolved_at` |
| `alert_events` | 历史告警与通知投递日志 | `id`, `server_id`, `rule_type`, `severity`, `status` (`firing`/`resolved`), `title`, `detail_json`, `notify_status`, `notify_error`, `created_at` |
| `notification_channels` | 通知渠道配置 | `id`, `type` (`email` / 预留 `telegram`/`wecom`/`feishu`/`dingtalk`/`webhook`), `name`, `config_enc`, `enabled` |
| `system_settings` | 全局配置 | 时区、数据保留期、外部访问 URL（用于告警邮件直达链接）等 |

**数据保留与自动降采样策略**（我方默认决策，可调整）：
- `agent_metrics_raw`（5 秒粒度）：保留 **48 小时**。
- `agent_metrics_rollup`：`1m` 保留 **7 天**，`5m` 保留 **30 天**，`1h` 保留 **365 天**。
- `provider_traffic_snapshots`（默认 5 分钟一次）：体积极小，保留 **365 天**。
- 后台定时清理与聚合任务每 5 分钟运行一次，20 台机器运行一年数据库体积可控在 ~100–200 MB 以内。

---

### 5.3 轻量级 Agent 设计（`servermonitor-agent`）

- **采集项**：
  - CPU 使用率（基于 `/proc/stat` 差值）
  - 内存占用（基于 `/proc/meminfo`，使用 `MemTotal - MemAvailable` 计算真实已用内存，避免把 Linux Page Cache 误报成高内存）
  - 磁盘占用（基于 `statfs`，默认统计根分区 `/` 及常见挂载点，自动排除 `tmpfs`/`overlay`/`squashfs`/`proc` 等伪文件系统）
  - 系统负载（`/proc/loadavg`）与运行时长（`/proc/uptime`）
  - 实时网卡速率 RX/TX bps（基于 `/proc/net/dev` 差值；自动识别主公网/默认路由网卡，排除 `lo`/`docker*`/`veth*`/`br-*` 虚拟网卡，也支持配置参数手动指定网卡名；妥善处理计数器回绕与系统重启）
- **通信与断线重连**：
  - 默认每 `5 秒` 上报一次（可配置 `3~30 秒`）。
  - 优先使用持久 **WebSocket**（路径 `/api/agent/ws`，Header 携带 `Authorization: Bearer <agent_token>`）；若中间反向代理不支持 WebSocket，自动降级为 **HTTPS POST**（`/api/agent/push`）。
  - 断线后采用带抖动的指数退避重连（1s → 2s → 4s → … 上限 30s），本地缓存最近 2 分钟采样点（内存环形缓冲，上限固定），短时网络抖动恢复后可补传，避免曲线断点。
- **零侵入安装与只读安全**：
  - 在 Web 后台新建服务器后自动生成一条一键安装命令（下载匹配架构的二进制、写入 `/etc/servermonitor-agent/config.yaml` 并注册 `systemd` 服务，以普通或只读最小权限运行）。
  - Agent **不接受任何远程命令执行或控制指令**，确保即使控制端被入侵也无法通过 Agent 反向控制被监控服务器。

---

### 5.4 运营商采集插件层（Provider Adapter）

#### 统一接口抽象
每个运营商适配器实现统一的 Go 接口，新接入其他服务商（如搬瓦工 KiwiVM、阿里云、Vultr、Hetzner）只需实现该接口并注册即可：

```go
type ProviderAdapter interface {
    Type() string
    Capabilities() ProviderCapabilities // 是否支持自动发现实例、官方配额、历史带宽曲线
    ValidateCredentials(ctx context.Context, creds RawCredentials, cfg AccountConfig) error
    DiscoverResources(ctx context.Context, creds RawCredentials, cfg AccountConfig) ([]DiscoveredResource, error)
    FetchQuota(ctx context.Context, creds RawCredentials, binding ProviderBinding) (*TrafficQuotaSnapshot, error)
    FetchBandwidthSeries(ctx context.Context, creds RawCredentials, binding ProviderBinding, from, to time.Time) ([]BandwidthPoint, error)
}
```

#### 适配器 1：RackNerd（`racknerd_solusvm`）
- **认证与配置**：面板地址（默认 `https://ctrl.racknerd.com`，兼容其他 SolusVM 面板）、单机 `API Key`、`API Hash`。
- **请求方式**：使用 `POST <panel_url>/api/client/command.php`（表单体传 `key`, `hash`, `action=info`, `bw=true`, `ipaddr=true`），避免把凭据暴露在 URL Query 或中间代理日志中。
- **响应解析**：将 SolusVM 返回的 XML 片段包裹 `<root>...</root>` 后解析 `<status>` 与 `<bw>total,used,free,percentage</bw>`（单位均为字节）。
- **周期重置检测**：由于 SolusVM 接口不直接返回下次流量重置日期，系统通过比对相邻快照判断周期重置——当最新 `used_bytes` 较上一有效快照**显著下降**（例如下降幅度 `> 20%` 且绝对减少量 `> 100 MB`）时，判定进入新计费周期，生成新的 `cycle_key` 并自动重置当期流量配额告警状态。
- **计费口径标注**：`billing_direction = both`（RX+TX 双向计费）。
- **容错**：单次请求超时/5xx 时保留上次成功数据并记录 `last_sync_error`，采用指数退避重试，避免因面板短暂维护导致图表归零或误报警。

#### 适配器 2：腾讯云（`tencent_cloud`）
- **认证与配置**：账号级 `SecretId`、`SecretKey`、需扫描的地域列表（如 `ap-shanghai`, `ap-guangzhou`, `ap-hongkong`, `ap-singapore` 等）。
- **自动发现**：配置账号后可在 UI 一键拉取所选地域下的所有 Lighthouse 与 CVM 实例列表，勾选需要纳入监控的实例并绑定到已有或新建的逻辑服务器。
- **轻量应用服务器（Lighthouse）**：
  - 调用 `lighthouse:DescribeInstancesTrafficPackages` 获取每月流量包 `TrafficPackageTotal`、`TrafficUsed`、`TrafficPackageRemaining` 以及 `StartTime` / `EndTime`（精确计算 `cycle_key` 和剩余天数）。
  - 调用 `monitor:GetMonitorData`（`Namespace: QCE/LIGHTHOUSE`，`MetricName: LighthouseOuttraffic` / `LighthouseIntraffic`，维度 `InstanceId`）拉取云监控历史/实时带宽曲线。
  - 计费口径标注：`billing_direction = outbound`（仅计公网出流量）。
- **云服务器（CVM）**：
  - 调用 `cvm:DescribeInstances` 获取实例公网 IP、计费模式（`InternetChargeType`）与带宽上限（`InternetMaxBandwidthOut`）。
  - 调用 `monitor:GetMonitorData`（`Namespace: QCE/CVM`，`MetricName: WanOuttraffic` / `WanIntraffic`，维度 `InstanceId`）拉取外网出入带宽曲线，并可通过积分估算当月累计外网出流量。
  - 若 CVM 为按量流量计费且用户设置了 `custom_monthly_quota_bytes`，则同样接入流量配额进度条与超额告警。
- **接入回填**：新绑定腾讯云实例时，自动调用一次 `GetMonitorData` 回填最近 24 小时（或 7 天）的带宽曲线，开箱即有历史趋势。

---

### 5.5 告警引擎与通知系统

#### 三大核心告警规则（默认开启全局模板，支持按单机覆盖）

1. **服务器离线告警（`offline`）**
   - **判定**：仅针对 `agent_status` 曾上线过的机器（避免新建未安装 Agent 的机器误报）。当距离最后一次心跳超过宽限期（默认 **60 秒**，可配 30~600 秒）判定进入 `FIRING` 并发送告警邮件。
   - **恢复**：Agent 恢复心跳并稳定在线 **15 秒**后状态转为 `OK`，发送恢复通知邮件（含总离线时长）。

2. **流量配额即将耗尽告警（`traffic_quota`）**
   - **判定**：基于运营商官方快照的 `used_pct`（或 CVM 自定义月预算），支持多级阈值（默认 **80%（警告）/ 90%（严重）/ 95%（紧急）**，用户可自由增删）。
   - **防重复机制**：按 `(server_id, tier, cycle_key)` 锁定——同一计费周期内，每个档位**只触发一次**，彻底杜绝每 5 分钟刷屏；当检测到月流量重置进入新 `cycle_key` 后自动解锁。

3. **带宽异常飙升告警（`bandwidth_spike`）**
   - **数据源与方向**：优先采用 Agent 实时网卡速率（响应最快）；未装 Agent 时回退到运营商云监控速率。方向可按服务器配置：`total (RX+TX)`（RackNerd 默认）、`outbound (TX)`（腾讯云轻量默认）或 `inbound (RX)`。
   - **双触发模式（可任选或并用）**：
     - **静态上限模式**（默认推荐）：速率连续 **3 分钟**（可配）超过固定阈值（例如 `>= 50 Mbps`）触发，过滤几秒钟的正常突发。
     - **基线突增模式**（可选开启）：速率连续 **3 分钟** 超过过去 24 小时基线（中位数）的 **N 倍**（默认 `3x`），且同时高于最低底噪门槛（默认 `>= 10 Mbps`，防止平时 0.1 Mbps 涨到 0.5 Mbps 误报）。
   - **冷却与恢复**：触发后进入冷却期（默认 **30 分钟**，可配），冷却期内不重复发邮件；当速率连续 **2 分钟**回落到阈值下方时，发送恢复通知邮件（附峰值速率与持续时长）。

4. **附加诊断保护（`provider_sync_error`，低优先级可选）**
   - 若某台机器的运营商 API 连续同步失败超过 **1 小时**（例如 API Key 被重置或权限失效），在面板高亮提示并可选发一封提醒邮件，避免流量监控“静默失效”。

#### 通知渠道架构（`Notifier` 接口）

```go
type Notifier interface {
    Type() string // "email" | "telegram" | "wecom" | "feishu" | "dingtalk" | "webhook"
    Validate(configJSON []byte) error
    Send(ctx context.Context, configJSON []byte, msg AlertMessage) error
}
```

- **v1 完整实现：`email`（SMTP）**
  - 支持标准 SMTP 配置（Host、Port、加密方式 `STARTTLS` / `SSL/TLS` / `None`、账号、密码/授权码、发件人地址与名称、多个收件人邮箱）。
  - 邮件采用清晰的 HTML + 纯文本双格式：主题带级别与机器名（如 `[严重] ddrn0 流量已达 85% (1.65 TB / 1.95 TB)`），正文含服务器名称、运营商、当前指标、阈值、触发时间与面板直达链接。
  - 后台提供「发送测试邮件」按钮，配置完即可验证投递成功。
- **v1 预留扩展位（接口与数据结构全部就绪）**：
  - `notification_channels` 表以 `type + 加密 config_enc` 通用方式存储，告警规则以 `channel_ids_json` 绑定任意多个通知渠道。
  - 后端代码预留 `telegram`、`wecom`、`feishu`、`dingtalk`、`webhook` 的 `Notifier` 注册结构与统一 `AlertMessage` 模型；前端通知配置页展示已启用的 Email 渠道，并预留可扩展渠道列表（标记“待启用/可扩展”），后续补充对应 `Send()` 实现即可无缝上线，无需改数据库或告警引擎。

---

### 5.6 核心页面与交互布局（Web UI）

Web UI 编译为静态资源通过 `go:embed` 内嵌进控制端二进制，访问单一端口即可使用。

#### 1. 总览页（Dashboard Overview）
```text
+-------------------------------------------------------------------------+
| ServerMonitor      [总览]  [告警记录 (1)]  [运营商账号]  [设置]     [退出] |
+-------------------------------------------------------------------------+
| 在线服务器: 5 / 6   |  流量告警 (>=80%): 1 台  |  当前活跃告警: 1       |
+-------------------------------------------------------------------------+
| 筛选: [全部运营商 v] [搜索名称/IP...]                        [+ 添加服务器] |
+-------------------------------------------------------------------------+
| [●] ddrn0 (RackNerd · New York)       CPU 12%  RAM 38%  Disk 44%        |
|     192.3.81.206  |  实时: ↓ 1.2 / ↑ 3.4 Mbps                           |
|     官方流量 [█████████████████░░░] 85%  (1.65 TB / 1.95 TB · 余 309 GB) |
+-------------------------------------------------------------------------+
| [●] tx-sh-01 (腾讯云 轻量 · 上海)      CPU 8%   RAM 52%  Disk 31%        |
|     124.x.x.x     |  实时: ↓ 0.4 / ↑ 1.8 Mbps                           |
|     月流量包 [████░░░░░░░░░░░░░░░░] 21%  (210 GB / 1000 GB · 12天重置)   |
+-------------------------------------------------------------------------+
```

#### 2. 单机详情页（Server Detail，对齐并增强运营商后台视角）
- **顶部信息栏**：主机名、在线状态、运营商与地域/节点、操作系统、运行时长、最后一次运营商 API 同步时间 +「立即同步」按钮。
- **核心流量配额卡片**（直观呈现类似 RackNerd `Bandwidth Usage` 卡片）：大号百分比、进度条（<70% 绿 / 70–85% 橙 / >=85% 红）、已用/总额/剩余、计费方向（双向 / 仅出流量）、周期重置信息与数据来源标签。
- **统一时间范围选择器**：`1 小时` / `6 小时` / `1 天` / `7 天` / `30 天` / `自定义`。
- **联动图表区（ECharts）**：
  1. **Bandwidth Graph（累计流量趋势图）**：展示运营商官方统计的周期累计已用流量走势，叠加配额红线。
  2. **Transfer Rate（实时/历史带宽速率图）**：展示 `RX` / `TX` / `Total (Mbps)` 曲线，支持一键切换「本机 Agent 高精度速率」与「运营商云监控速率（腾讯云）」对比。
  3. **常规状态监控图**：CPU 利用率、内存占用、磁盘使用率、系统负载。
- **单机告警规则与历史记录 Tab**：查看该机专属阈值覆盖和历史触发记录。

#### 3. 集成与系统设置页
- **运营商账号管理**：管理 RackNerd 单机 API 凭据与腾讯云 CAM 账号（带「测试连接」、腾讯云「发现实例」向导及只读 CAM 权限 JSON 一键复制）。
- **服务器管理与 Agent 部署**：新增/编辑服务器、一键复制带 Token 的 Agent 安装命令、重置 Agent Token。
- **告警规则配置**：编辑离线宽限、流量梯度档位、带宽突增规则与静默冷却时间。
- **通知渠道配置**：配置 SMTP 邮件与测试发送（同时展示预留的其他渠道接口位）。

---

### 5.7 安全与部署设计

- **鉴权与会话**：单管理员模式；首次启动通过初始化向导（或环境变量）设置管理员账号与密码（`bcrypt` 或 `argon2id` 哈希存储）；登录后发放 `HttpOnly + SameSite=Lax`（HTTPS 下加 `Secure`）签名 Cookie，登录接口加防爆破限流。
- **凭据加密**：所有运营商密钥（RackNerd Key/Hash、腾讯云 SecretId/SecretKey）与 SMTP 密码均使用 **AES-256-GCM** 加密存储。主密钥优先从环境变量 `SERVERMONITOR_MASTER_KEY` 读取；未设置时在数据目录自动生成随机 32 字节密钥文件（权限 `0600`）并在启动日志提示备份。
- **部署交付物**：
  - `docker-compose.yml` + 多架构 `Dockerfile`（仅需挂载 `/data` 卷保存 SQLite 与密钥，单容器开箱即用）。
  - 独立预编译二进制：`servermonitor-server` 与 `servermonitor-agent`（`linux/amd64`、`linux/arm64`），支持直接通过 systemd 或 Caddy/Nginx 反向代理部署。

---

## 6. 决策归属说明（用户决定 vs 默认设计决策）

为便于审阅确认，以下明确区分来源：

### 用户已确认的决策
- 核心覆盖范围：常规主机状态监控 + 运营商官方流量配额/走势监控 + 主动告警。
- 首批对接运营商：RackNerd（`ctrl.racknerd.com`）与腾讯云（Lighthouse / CVM），通过官方 API 接入，不做模拟登录。
- 整体路线：方案一（自研轻量一体化系统：推送式极简 Agent + 运营商 API 插件 + 独立 Web 面板）。
- 通知渠道：v1 实现发邮件（SMTP），同时保留其他通知渠道的扩展接口。
- 告警场景：离线、流量快耗尽、带宽异常飙升三类主动提醒。

### 我方补充的默认设计决策（请确认或修改）
1. **技术栈选型**：后端与 Agent 采用 **Go**（静态编译零依赖、极低内存），存储采用 **SQLite（WAL 模式，纯 Go 驱动）**，前端采用 **React + TypeScript + ECharts** 并内嵌进单二进制。
2. **定位边界**：v1 保持严格只读监控，不做远程重启/关机/自动断网，采用单管理员账号登录。
3. **采集频率与数据保留**：Agent 默认 `5s` 推送（48h 原始 + 7d/30d/365d 自动降采样），运营商 API 默认 `5m` 拉取（保留 365 天）。
4. **告警默认参数**：离线宽限 `60s`（恢复确认 `15s`）；流量配额默认 `80% / 90% / 95%` 分级且每周期每档仅发一次；带宽飙升支持静态上限与 24h 基线倍率双模式，默认持续 `3 分钟`触发、冷却 `30 分钟`；附带运营商 API 连续失败 `> 1 小时`的异常提醒。
5. **RackNerd 周期重置判定**：采用快照显著回落自动识别新周期；腾讯云 Lighthouse 直接使用 API 返回的流量包起止时间。

---

## 7. 留给实现阶段的细节（Left to the Builder）

以下工程细节无需在设计阶段锁定，交由实现计划与开发阶段按最佳实践决定：
- Go HTTP 路由框架（如标准库 `net/http`、`chi` 或 `gin`）与 SQLite 迁移工具选型。
- 腾讯云 API 调用方式（使用官方 `tencentcloud-sdk-go` 子模块或轻量自实现 TC3-HMAC-SHA256 客户端以控制二进制体积）。
- 前端 UI 组件库与主题样式细节（如 Tailwind CSS 搭配基础组件库，支持深浅色切换）。
- 具体 API 路由路径细节、分页参数格式、Agent 一键安装脚本模板与 `systemd` Unit 配置细节。
- 单元测试、Mock Provider/SMTP 测试用例组织方式与构建脚本（Makefile / Dockerfile 细节）。
