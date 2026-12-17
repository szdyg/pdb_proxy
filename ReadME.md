# pdb_proxy

pdb代理服务器，用于加速符号（msdl.microsoft.com）下载，同时可以保留一份符号表存在本地，作为节点提供服务。

# 部署

```shell
git clone https://github.com/szdyg/pdb_proxy.git
cd pdb_proxy

# 启动
docker compose up -d

# 停止
docker compose down

# 更新到最新镜像
docker compose pull && docker compose up -d

# 查看日志
docker compose logs -f
```

默认监听 9000 端口，符号缓存在当前目录下的 `./pdb`。

`docker-compose.yml` 使用 GitHub Container Registry（GHCR）的 `ghcr.io/szdyg/pdb_proxy:latest` 多架构镜像，支持 `linux/amd64` 和 `linux/arm64`，无需在 Compose 中指定平台。

服务入口由 nginx 反向代理，对外仅开放 HTTPS。`PDB_SERVER` 也只接受 HTTPS，上游重定向到 HTTP 时会拒绝下载。

## 镜像发布（维护者）

1. 打开 **Actions → 发布多架构 Docker 镜像 → Run workflow**，选择要发布的分支后手动运行。工作流使用 GitHub 自动提供的 `GITHUB_TOKEN` 登录 GHCR，无需额外配置凭据。
2. 工作流会构建并推送 `linux/amd64`、`linux/arm64` 镜像，同时更新 `latest` 和 `sha-<完整提交哈希>` 两个标签。
3. 首次发布后，在 GHCR 的软件包设置中将 `pdb_proxy` 设为 **Public**，部署节点才能匿名拉取；私有软件包需要先在节点上执行 `docker login ghcr.io`。

发布完成后，部署节点执行 `docker compose pull && docker compose up -d` 即可使用新镜像。

# 配置说明

通过环境变量配置，在 `docker-compose.yml` 的 `environment` 中设置：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `SERVER_PORT` | `0.0.0.0:9000` | 监听地址和端口 |
| `PDB_DIR` | `/pdb` | 缓存pdb的目录（容器内路径，通过 `volumes` 映射到宿主机） |
| `PDB_SERVER` | `https://msdl.microsoft.com/download/symbols` | 远端 PDB 服务器，仅支持 HTTPS |
| `PDB_CACHE_MAX_SIZE` | `0` | 完整缓存文件的容量上限；`0` 表示不限容量。支持 `B`、`KB`、`MB`、`GB`、`TB`，采用二进制单位，例如 `100GB` |
| `PDB_CACHE_CLEAN_INTERVAL` | 空 | 容量检查周期；为空时不定时检查，只支持正整数天，例如 `1d`、`7d`；`1d` 等于 24 小时，不支持 `1h` |

## 缓存容量清理

设置 `PDB_CACHE_MAX_SIZE` 后，服务启动时会立即检查一次。`PDB_CACHE_CLEAN_INTERVAL` 默认为空，不执行周期检查；设置为 `1d` 等值后才按周期检查。超过上限时，按文件**修改时间**从旧到新删除，直到缓存不高于上限；缓存命中不会刷新修改时间，因此这不是 LRU。

容量统计不包含 `.dl-*` 下载临时文件，清理器也不会删除它们，仍在进行的下载不会被中断。临时文件及正在写入的数据不计入上限，所以磁盘实际占用可能暂时高于配置值。被清理的符号在下次请求时会重新回源下载。

例如，在 `docker-compose.yml` 中设置：

```yaml
environment:
  - PDB_CACHE_MAX_SIZE=100GB
  - PDB_CACHE_CLEAN_INTERVAL=1d
```

# 可用节点

https://msdl.szdyg.cn/download/symbols

[节点测试下载](https://msdl.szdyg.cn/download/symbols/wrpcrt4.pdb/0DBDD41E0805EAAB4F3FE2365B9EC7A91/wrpcrt4.pdb)

[一键配置工具](https://github.com/szdyg/pdb_config_tool)

# other

如果不需要缓存pdb到本地，推荐直接使用nginx反向代理加速。

参考：https://blog.sunflyer.cn/archives/848
