# UMI 数据中心

UMI 数据中心是一个基于 Go 的本地采集数据管理与对象存储上传工具，用于扫描、筛选、校验和上传 ISuit-V3 / UMI_v3 数据集。

程序内嵌 Web 前端资源，Windows 和 Linux 均提供独立可执行文件。配置与运行记录保存在 SQLite 数据库中，无需单独部署 Web 服务，也不依赖 Python 或外部 `ossutil` 命令行工具。

## 当前界面与功能

当前 Web 界面以**数据列表**和**上传记录**两个视图为主，不包含独立的统计页、视频管理页或单独的配置管理页面。配置、视频预览、目录整理、日志等操作通过弹窗或列表操作完成。

- **数据列表**：扫描本地数据根目录，识别 ISuit-V3 / UMI_v3 数据集；支持按数据类型、状态、设备、日期、人员、任务、地点、关键字和视频时长筛选。
- **上传记录**：查看历史上传结果和状态。
- **对象存储**：支持阿里云 OSS，以及兼容 S3 API 的 MinIO / S3。
- **上传与校验**：支持快速校验、深度校验、失败重试；已完成的数据集文件在重试时会跳过。
- **上传策略**：支持按文件夹（`folder`）、按分片（`slice`）和流水线（`pipeline`）方式处理上传任务。
- **完成标记**：受管理的数据类型在数据文件上传并核对后生成并校验 `manifest.json`，最后写入 `_READY` 标记。MK_UMI 和 MK_MK 类型按非托管类型直传，不使用该完成标记流程。
- **视频预览与目录整理**：在数据列表相关操作中预览 UMI_v3 视频，并执行支持的数据目录移动/整理操作；这些不是独立页面。
- **统计与导出**：数据列表提供汇总、明细和 Excel 导出；支持导出数据及上传记录。
- **运行中调优**：可在任务运行期间调整上传并发，并启用动态带宽调优；调整不会主动中断正在执行的对象上传。
- **实时状态与日志**：通过 SSE 推送运行状态和日志；支持查看、筛选、复制及导出完整日志。
- **视频时长与数据类型筛选**：支持自定义最短/最长时长范围，并支持 MK_UMI、MK_MK 等数据类型筛选。

## 下载

前往 [GitHub Releases](https://github.com/xuelangyun/umi_upload/releases) 下载最新版本。

当前自动发布提供以下 Windows AMD64 和 Linux AMD64 产物：

| 文件 | 用途 |
| --- | --- |
| `umi_upload.exe` | Windows 单文件可执行程序 |
| `umi_upload-windows-amd64.zip` | Windows 压缩包，包含程序及启动辅助文件 |
| `umi_upload-linux-amd64` | Linux AMD64 可执行程序 |
| `umi_upload-linux-amd64.zip` | Linux AMD64 压缩包 |
| `SHA256SUMS.txt` | 发布文件 SHA-256 校验值 |

自动构建发布保留最近 **2 个 Release**。

## Windows 使用

1. 下载并解压 Windows 压缩包，或直接下载 `umi_upload.exe`。
2. 双击 `umi_upload.exe` 启动。
3. 程序启动本地 Web 服务并打开默认浏览器。
4. 在数据列表中添加数据目录并扫描；通过「配置」弹窗设置对象存储和上传参数。

默认访问地址：

```text
http://127.0.0.1:8765
```

可通过命令行参数调整监听地址、端口和数据库位置：

```powershell
.\umi_upload.exe --port 8765 --host 127.0.0.1 --db umi_web.db --no-browser
```

## Linux 使用

下载并解压 `umi_upload-linux-amd64.zip`，在终端中运行：

```bash
chmod +x ./umi_upload-linux-amd64
./umi_upload-linux-amd64
```

默认访问地址：

```text
http://127.0.0.1:8765
```

如需在其他设备访问，可按需指定监听地址；请结合实际网络环境设置访问控制：

```bash
./umi_upload-linux-amd64 --host 0.0.0.0 --port 8765
```

## 首次配置

启动后，在页面右上方点击「配置」，在配置弹窗中完成以下设置：

1. 配置数据使用的对象存储类型：
   - **阿里云 OSS**：使用阿里云 OSS Go SDK。
   - **MinIO / S3**：使用 S3 兼容接口和 AWS Signature V4。
2. 填写 Endpoint、Access Key、Secret Key、Bucket 等连接信息。
3. 根据数据规模和网络条件设置上传并发、分片并发、重试和上传策略。
4. 如需保存多套连接参数，可在配置方案区域另存为、切换或删除配置方案。
5. 返回数据列表，添加数据根目录并执行扫描，然后选择数据集进行校验或上传。

程序配置、任务状态和上传记录保存在 SQLite 数据库（默认文件名：`umi_web.db`）。请在升级程序前自行备份需要保留的数据库文件；不同版本间不承诺旧数据库结构兼容。

## 上传策略说明

| 策略 | 说明 |
| --- | --- |
| `folder` | 按文件夹组织上传任务 |
| `slice` | 按分片处理，上传前执行哈希及远端清单核对 |
| `pipeline` | 按会话流水线连续处理和上传 |

阿里云 OSS 使用官方 Go SDK；MinIO / S3 使用 S3 兼容接口。不同存储后端的断点续传和失败恢复能力由对应 SDK/API 能力决定。MinIO / S3 上传中，失败的单个大文件可能需要从头重新上传；已成功上传的文件在数据集重试时会跳过。

## 动态上传带宽调优

在「配置」弹窗的存储与重试配置区域设置动态上传带宽调优。可设置目标总上传带宽、自动调优开关、文件级并发上限和对象分片并发上限。

- 自动调优根据应用观测到的上传吞吐动态调整任务准入和后续对象上传的分片并发。
- 运行中可以调整并发参数，无需停止程序；已开始的对象上传不会因调优而主动取消。
- 将目标带宽设置为 `0` 表示持续探索当前环境可达到的吞吐上限。
- 实际速度仍受对象存储服务端、运营商线路、磁盘和 CPU 等因素影响。程序不会控制路由器的多 WAN 连接分配，也不能保证达到设定带宽。

## 开发与构建

环境要求：Go 1.26 或更高版本。

```bash
# 获取依赖
go mod download

# 运行测试
go test ./...

# 当前平台运行
go run .

# Windows AMD64 构建
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o umi_upload.exe .

# Linux AMD64 构建
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o umi_upload-linux-amd64 .
```

## 自动构建发布

GitHub Actions 工作流位于 `.github/workflows/release.yml`：

- 推送到 `main` 分支或手动触发工作流时，构建 Windows AMD64 和 Linux AMD64 版本。
- 自动生成压缩包及 `SHA256SUMS.txt`，并创建以构建编号和提交短 SHA 命名的 GitHub Release。
- 自动清理较旧版本，仅保留最近 2 个 Release。

## 说明

- Web 管理界面默认仅监听本机地址 `127.0.0.1`。
- 如修改为监听 `0.0.0.0`，请确保服务所在网络可信，并自行配置必要的网络访问限制。
- 本项目面向现代浏览器环境，前端静态资源随 Go 程序一起发布。
