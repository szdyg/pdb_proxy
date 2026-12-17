package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"pdb_proxy/conf"
	"pdb_proxy/pdb"
)

const symbolRoute = "/download/symbols/:pdbname/:pdbhash/:pdbname"

func main() {
	if err := pdb.ValidateUpstream(conf.PdbServer); err != nil {
		log.Fatal("PDB_SERVER 必须是有效的 HTTPS 地址：", err)
	}
	gin.SetMode(gin.ReleaseMode)

	// 默认不限容量；启用后启动时先清理一次，配置周期后再定时清理。
	go pdb.RunCacheCleaner(context.Background(), conf.PdbDir, conf.PdbCacheMaxSize, conf.PdbCacheCleanInterval)

	r := gin.Default()
	r.GET(symbolRoute, pdb.PdbQuery)
	// 部分符号工具会先用 HEAD 探测符号是否存在，再发 GET 下载。
	r.HEAD(symbolRoute, pdb.PdbQuery)

	srv := &http.Server{
		Addr:    conf.ServerPort,
		Handler: r,
		// 不设 WriteTimeout：符号文件可能有几百 MB，写超时会掐断正常的大文件下载。
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// ReleaseMode 下 gin 不会打印 Run 的错误，直接 Fatal，避免监听失败时静默退出。
	log.Fatal(srv.ListenAndServe())
}
