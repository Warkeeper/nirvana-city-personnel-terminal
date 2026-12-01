# 涅槃城人事部管理终端

这是一个 Go + SQLite 的离线单机应用。运行时只需要编译出的二进制文件和同级 `data` 目录中的 SQLite 数据，不需要 Node/npm、Java、Maven、Python、SQLite DLL 或外部静态资源目录。

## 运行

```powershell
go run ./cmd/ncpt
```

程序会监听 `127.0.0.1:23458`，如果端口已被占用则回退到随机端口，并自动打开浏览器。默认数据目录在二进制同级：

- `data/ncfms.db`
- `data/backups`
- `data/ncfms.lock`
- `data/ncfms.url`

可通过参数指定数据目录：

```powershell
ncpt.exe -data-dir D:\ncfms-data
```

同一个 `data-dir` 只允许一个实例运行。第二个实例会读取已运行实例的 URL，打开浏览器后退出。

## 服务器反向代理部署

服务端部署仍保持应用本机监听，不需要把程序改成公网监听。推荐启动方式：

```powershell
ncpt.exe --no-browser -data-dir D:\ncfms-data
```

公网入口放在 HTTPS 反向代理层，并在反代层做 Basic Auth、IP 白名单或 VPN/Tailscale 等访问控制。应用自身不提供公网登录保护，不能直接裸露到公网。

挂载到 `/ncpt/` 时，让反向代理剥离 `/ncpt/` 前缀后转发到本机端口：

```nginx
location = /ncpt {
    return 301 /ncpt/;
}

location ^~ /ncpt/ {
    auth_basic "NCPT";
    auth_basic_user_file /etc/nginx/.htpasswd;

    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;

    proxy_pass http://127.0.0.1:23458/;
}
```

不要在公网根路径单独配置 `/api/v1` 代理；公网访问面应统一限制在 `/ncpt/` 下。本机直接访问 `http://127.0.0.1:23458/` 的使用方式保持不变。

## Excel 合并导入

离线维护时可以用当前 Go 版本导出的 10-Sheet xlsx 合并导入本地 SQLite，也兼容旧版 7、8 表导出：

```powershell
ncpt.exe --merge .\data.xlsx
ncpt.exe --data-dir D:\ncfms-data --merge .\data.xlsx
```

merge 模式不会启动 HTTP 服务，也不会打开浏览器。它会复用单实例锁；如果同一个 `data-dir` 正在运行应用，命令会失败并提示先关闭应用。

当前导出包含 10 个 Sheet：`数据库`、`金条流水`、`玩家进出城记录`、`身份历史`、`时长增加记录`、`开城记录`、`已取消进出城记录`、`出城记录`、`公司配置`、`公司成员登记`。旧版 7 表、8 表仍可合并，缺少公司表时保留现有公司数据。

导入前会先创建 `data/backups/ncfms-merge-*.db` 备份；备份失败会阻止导入。整个合并在一个 SQLite 事务内完成，任何行解析、类型冲突、缺字段或编号格式错误都会回滚全部变更。

居民编号列必须是文本单元格，导入时只 trim 首尾空白；数字型编号单元格会直接报错，避免丢失前导零。`数据库` Sheet 的 `金条余额` 是最终余额，导入金条流水只补历史记录，不重新计算余额。

`出城记录`保存每次出城、回城时间及操作员；未回城记录的回城字段为空。它目前只保存在本地 SQLite 与全量 Excel 中，不进入 admin 云同步协议。

`--merge` 成功后会在本地待发队列中留下一条当前投影校准标记。下次自动同步时才从正式表读取居民、金条和进出城当前投影；不在 SQLite 中保存一份完整快照。

## 城邦运营

在首页点击“配置城邦组织”，选择已有常驻居民作为组织账户，可选填对应部门。每个部门可绑定一个启用组织，已有组织升级后可在卡片上点击“配置”绑定。开城期间可登记本场成员和工时，闭城后可按组织和场次查看历史。

在“身份管理”的新身份预览中可查看收款组织、金额和流水备注。城邦居民首次完成部门实习为该组织记入 2 根运营收入，首次成为正式员工记入 10 根。每人每部门每阶段限一次。“实习结束”与“实习完成”共用一次资格。升级、导入和首次建档会登记已达成阶段。若变更时缺少启用的组织，本次只登记达成，可在组织卡片手工补记运营收入。作废收入会回退余额，该阶段仍计为已达成。

组织卡片支持运营收入、运营支出和运营拨付，闭城后也可登记。收支沿用普通存取的余额和当日支出计算。运营拨付只增加城邦当日支出，账户余额变动为 0 根。三种类型均可在流水、汇总、Excel 以及 Admin 同步中区分。

升级时先确认 Admin 已执行原组织表迁移 `sql/migrations/20261114_add_ncpt_companies.sql`，再执行 `sql/migrations/20261201_add_ncpt_company_department.sql`，部署新版 Admin 接收端，最后更新终端程序。终端启动时自动备份并迁移 SQLite。Excel 沿用原工作表名，“公司配置”新增“绑定部门”，“数据库”新增“已达成运营阶段”。旧工作簿缺少这些列时，已有绑定和阶段记录继续有效。

## Admin 近实时自动同步

启动 NCPT 前配置：

```powershell
$env:NIRVANA_NCPT_SYNC_ADMIN_BASE_URL="https://nirvana-notes.cn/nirvana-city-admin"
$env:NIRVANA_NCPT_SYNC_PASSWORD="your_ncpt_upload_password"
ncpt.exe
```

每个成功的本地业务事务会在同一 SQLite 事务中追加或合并一条待发投影，提交后由后台发送器立即处理，不等待网络请求完成就向当前操作返回。Admin 确认后会物理删除该待发行；网络中断时按指数退避重试，重启后续传。积压时每批最多 100 笔变更。

本地状态可通过页面的「云端上传」弹窗或 `GET /api/v1/cloud/ncpt/status` 查看，并可用 `POST /api/v1/cloud/ncpt/retry` 立即重试。页面不显示、不保存自动同步密码。永久 4xx 错误会留为 blocked，不会静默丢失；其他无依赖变更仍可继续同步。

升级时不会自动上传旧数据；只同步升级后的操作。离线期间待发队列会临时增长，恢复后行会被删除且 SQLite 可重用释放页；不会定时执行 `VACUUM`。

## 构建

主包路径是 `./cmd/ncpt`。普通的 `go build ./cmd/ncpt` 会通过 `go:embed` 把 `frontend/` 当前内容直接嵌入二进制，但不会预先检查前端文件。

推荐使用根目录的一键构建脚本。默认检查前端 JavaScript 和离线资源，然后生成 Windows amd64 二进制：

```powershell
.\build.ps1
```

也可以指定 README 支持的 macOS 目标：

```powershell
.\build.ps1 -TargetOS darwin -TargetArch amd64
.\build.ps1 -TargetOS darwin -TargetArch arm64
```

在 Linux 上默认构建 amd64，传入 `arm64` 可构建 ARM64：

```bash
bash ./build.sh
bash ./build.sh arm64
```

产物输出到 `dist/`：

- `ncpt-windows-amd64.exe`
- `ncpt-darwin-amd64`
- `ncpt-darwin-arm64`
- `ncpt-linux-amd64`
- `ncpt-linux-arm64`

两个脚本都会检查必需的前端文件，执行 `node --check frontend/static/app.js`，使用仓库本地 Go 缓存和进程级 `CGO_ENABLED=0`，最后打印产物大小与 SHA-256。构建机器需要安装 Node.js 和 Go；最终二进制已经包含前端和 `modernc.org/sqlite`，运行时不需要 Node/npm、外部静态资源或 SQLite DLL。

## 数据和备份

SQLite 是唯一业务事实来源。前端所有业务读写都走本机 REST API，写操作在 SQLite 事务提交成功后才返回成功。

数据库启用：

- WAL
- foreign_keys
- synchronous FULL
- busy_timeout

开城前和 migration 前会自动做 SQLite 一致性备份，备份文件放在 `data/backups`，保留最近 20 份。备份失败会阻止开城或 migration。 

手工恢复方式：

1. 退出应用。
2. 备份当前 `data/ncfms.db`。
3. 从 `data/backups` 选择要恢复的 `ncfms-*.db`。
4. 将该备份复制为 `data/ncfms.db`。
5. 重新启动应用。

## 当前限制

- 保留的手工云端上传仍是全量快照接口；日常操作应使用上述自动增量同步。
- 浏览器端 Excel 导入已移除；只保留从 SQLite 全量导出 xlsx，以及离线 CLI `--merge` 合并当前 10-Sheet 或旧版 7、8-Sheet 导出文件。
- macOS 构建产物未签名，首次运行可能需要用户手动允许。
