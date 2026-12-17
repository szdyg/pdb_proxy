package pdb

import (
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"
	"pdb_proxy/conf"
)

// 符号服务器的 hash 段是 GUID+age（PDB）或 timestamp+size（PE），只可能是十六进制。
var pdbHashRe = regexp.MustCompile(`^[0-9A-Fa-f]{8,40}$`)

// 合并同一符号的并发回源：N 个客户端同时请求未缓存符号时只打一次上游。
var downloadGroup singleflight.Group

func PdbQuery(c *gin.Context) {
	pdbName := c.Param("pdbname")
	pdbHash := c.Param("pdbhash")

	// 显式校验，不依赖 http.ServeFile 内部的 containsDotDot 兜底防穿越。
	if !validPdbName(pdbName) || !pdbHashRe.MatchString(pdbHash) {
		respondNotFound(c)
		return
	}

	pdbQuery := pdbName + "/" + pdbHash + "/" + pdbName
	pdbPath := path.Join(conf.PdbDir, pdbQuery)

	if isUsableCacheFile(pdbPath) && servePdb(c, pdbPath) {
		return
	}

	resultCh := downloadGroup.DoChan(pdbQuery, func() (interface{}, error) {
		// 等锁期间可能已被同组的另一个请求下载完成。
		if isUsableCacheFile(pdbPath) {
			return nil, nil
		}
		return nil, DownLoadFile(conf.PdbServer+"/"+pdbQuery, pdbPath)
	})
	select {
	case result := <-resultCh:
		if result.Err != nil {
			respondNotFound(c)
			return
		}
	case <-c.Request.Context().Done():
		// 只释放当前 HTTP 请求；共享下载继续完成，供后续请求使用缓存。
		return
	}

	// 文件可能在回源结束后恰好被容量清理器删除。
	if !servePdb(c, pdbPath) {
		respondNotFound(c)
	}
}

// 返回 false 表示文件在发送前已不可用，且尚未写响应；缓存命中路径可重新回源。
func servePdb(c *gin.Context, pdbPath string) bool {
	// 先打开再响应：清理器即使同时删除目录项，已打开的文件仍能完整发送。
	file, err := os.Open(pdbPath)
	if err != nil {
		return false
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}

	// 路径里带 GUID，内容不可变，允许 CDN 和客户端长期缓存。
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(c.Writer, c.Request, info.Name(), info.ModTime(), file)
	return true
}

// respondNotFound 的响应体必须为空：symsrv 会把非空的错误响应当成有效负载存进本地缓存。
// 临时回源故障也返回 404，禁止共享缓存把故障固化成负缓存。
func respondNotFound(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Status(http.StatusNotFound)
}

func validPdbName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\`)
}

func isUsableCacheFile(p string) bool {
	fi, err := os.Stat(p)
	// 空文件不是有效符号；视为未命中可自动修复历史遗留的坏缓存。
	return err == nil && fi.Mode().IsRegular() && fi.Size() > 0
}
