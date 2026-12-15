# gateway 日志保留与清理说明

记录日期：2026-11-20；数据库日志清理最近核实：2026-12-15（其他项目见各节日期）
适用范围：生产 gateway 主机（SSH 别名 `gateway`，Ubuntu，服务器时区 CST / Asia/Shanghai）

本文只记录已在服务器上核实的事实，不包含任何密码、连接串或环境文件内容。

## 1. 结论

2026-12-15 已暂停数据库请求日志自动清理，其他清理任务保持不变。后续如出现容量、查询或备份压力，参见[请求日志容量管理与历史归档方案](../doc/todo/planned/gateway-log-storage-and-archiving.md)（尚未实施）。

| 类别 | 对象 | 机制 | 是否自动 | 保留期 |
| --- | --- | --- | --- | --- |
| 数据库请求日志 | PostgreSQL `new-api` 库的 `public.logs` 表 | systemd timer + shell 脚本执行 SQL `DELETE` | **已暂停，重启后仍停用** | 脚本仍配置 90 天，不再定时执行 |
| 应用日志文件 | `/opt/new-api/instances/*/logs/oneapi-*.log`，`/var/log/new-api-upgrade-*.log` | systemd timer + `find -delete` | 每天自动 | 90 天 |
| 系统日志 | systemd journal | `journald.conf.d/retention.conf` | 持续自动 | 按总量上限 1G 截断，实际保留约 4.7 天（2026-11-23），不是 90 天 |
| 系统日志（nginx 等） | `/var/log/*` | `logrotate.timer` | 每天 00:00 自动 | 以 logrotate 配置为准（未核实具体保留份数） |
| 应用级手动清理 | `logs` 表 | `POST /api/system-task/log-cleanup?target_timestamp=<unix秒>` | 否，需手动触发 | 由调用方指定 |

## 2. 数据库请求日志自动清理（重点）

### 2.1 组成

- Timer：`/etc/systemd/system/new-api-db-log-cleanup.timer`
  - `OnCalendar=*-*-* 00:30:00`，`Persistent=true`，当前已停用。恢复启动时若错过计划时间，可能立即补跑一次。
- Service：`/etc/systemd/system/new-api-db-log-cleanup.service`（oneshot）
  - `ExecStart=/usr/local/sbin/new-api-db-log-cleanup.sh`
- 脚本：`/usr/local/sbin/new-api-db-log-cleanup.sh`（root 所有，权限 700，修改于 2026-11-10）
  - 读取 `/etc/new-api/logcleanup.env` 中的 PostgreSQL 连接参数（文件内容不记录在本文）。
  - `RETENTION_DAYS=90`，`BATCH=5000`。
  - 计算截止时间 `CUTOFF = 当前时间 - 90 天`（Unix 秒）。
  - 循环执行 `DELETE FROM public.logs WHERE id IN (SELECT id FROM public.logs WHERE created_at < CUTOFF ORDER BY id LIMIT 5000)`，直到删除 0 行。

### 2.2 脚本执行范围

- 脚本按 `created_at` 筛选，没有 `type` 过滤条件。即使 timer 停用，手动运行脚本仍会删除 `logs` 表中所有类型超过 90 天的记录。
- 用量报表及汇总、明细导出依赖 `logs` 中的消费记录（`model/usage_report.go`、`model/usage_export.go`）。`quota_data` 不含计费组织快照，不能完整替代原始明细。

### 2.3 运行状态（2026-12-15 核实）

- 当天 00:30:03 最后一次定时执行成功，`rows_to_delete=0`、`deleted=0`。
- 16:23:52（北京时间）执行 `systemctl disable --now new-api-db-log-cleanup.timer`。已核实 timer 为 `disabled`、`inactive`，无下次触发时间，关联 service 未运行。未修改脚本和单元文件。
- 原预计 2027-02-03 首次删除过期记录，暂停后该计划不再生效。恢复前先确认保留策略、归档和届时实际会删除的范围。

## 3. 应用日志文件自动清理

- Timer：`/etc/systemd/system/new-api-log-retention.timer`，`OnCalendar=daily`，`Persistent=true`，已启用。
- Service：`/etc/systemd/system/new-api-log-retention.service`，执行两条 `find ... -mtime +90 -delete`：
  - `/opt/new-api/instances/*/logs/oneapi-*.log`（文件修改时间超过 90 天）
  - `/var/log/new-api-upgrade-*.log`（文件修改时间超过 90 天）
- 当前这两类文件都还没有超过 90 天，所以尚未删除过文件。

## 4. 系统日志

- journald：`/etc/systemd/journald.conf.d/retention.conf`
  - `SystemMaxUse=1G`，`MaxRetentionSec=90day`。
  - **实际生效的是 1G 总量上限，`MaxRetentionSec=90day` 当前不会起作用。** journal 超过 1G 时会从最旧的文件开始删除。
  - 2026-11-23 核实：journal 占用 1000.0M（已达上限）；`journalctl` 显示最早可读条目为 2026-11-18 17:18:10，最新为 2026-11-23 09:38:07，即约 4.7 天。
  - 日志量大的时期，保留时间会更短。
- logrotate：`logrotate.timer` 每天 00:00 执行（nginx 访问日志 `/var/log/nginx/access.log` 已按天轮转并压缩）。具体 `/etc/logrotate.d/` 配置未逐项核实。

## 5. 应用代码中的清理逻辑

- `POST /api/system-task/log-cleanup?target_timestamp=<unix秒>`：手动触发，按批删除 `created_at` 早于指定时间的记录（`service/system_task.go`，`model/log.go` 的 `DeleteOldLogBatch`）。
- 这条路径**不在定时任务列表中**（定时任务仅有渠道测试、上游模型更新、Midjourney 轮询、异步任务轮询）。
- 环境变量 `LOG_SQL_CLICKHOUSE_TTL_DAYS` 只对 ClickHouse 日志库生效。gateway 使用 PostgreSQL，该设置不适用。
- `audit_logs` 表**不参与**用量日志的清理（见 `model/audit_log.go`）。
- 应用代码检查基于本地工作区 `dev` 分支；线上运行的是 v1.0.28，二者是否完全一致未验证。

## 6. 待确认事项

1. `new-api-db-log-cleanup.sh` 的删除范围是否应只包含部分 `type`（见 2.2）。
2. 统一保留 90 天不能满足历史报表和重新导出的需求。恢复前需确定消费、充值、退款等各类记录的保留期限。
3. 删除前是否需要备份或归档。
4. 应用代码与线上 v1.0.28 是否一致。
5. systemd journal 实际只保留约 4.7 天（见第 4 节）。如果需要更长的系统日志保留期，需要调高 `SystemMaxUse`，或降低日志量。这个取舍需要确认。

## 7. 复查命令

以下命令只读，可用于之后核对状态（在 gateway 上执行，数据库命令需要 root 或 postgres 权限）：

```bash
systemctl list-timers --all | grep -E 'new-api|logrotate'
systemctl status new-api-db-log-cleanup.timer new-api-log-retention.timer
journalctl -u new-api-db-log-cleanup.service --no-pager -n 20
journalctl --disk-usage
sudo -u postgres psql -d new-api -Atc "select min(created_at), count(*) from logs"
```

修改清理脚本或 timer 后，应重新记录本文，并更新"运行状态"和"待确认事项"。
