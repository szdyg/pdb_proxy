package pdb

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

const (
	// 包括排队和下载的总时长上限。符号文件可能有几百 MB，给足余量，
	// 真正用来兜住"上游卡死"的是 ResponseHeaderTimeout。
	downloadTimeout = 30 * time.Minute
	// 缓存文件权限。os.CreateTemp 建出来是 0600，rename 前显式放宽，
	// 便于 nginx 等其他进程直接读缓存目录。
	cacheFileMode = 0644

	// 限制活动回源数，避免大量不同符号请求耗尽连接和磁盘带宽。
	maxConcurrentDownloads = 8
	// 另外允许少量任务排队；活动与排队任务总数不能超过 downloadJobs 的容量。
	maxQueuedDownloads = 64

	tempPrefix = ".dl-"
	// 清理临时文件的年龄阈值，必须大于 downloadTimeout，
	// 这样永远不会误删一个仍在进行中的下载。
	tempFileTTL = time.Hour
)

var (
	downloadSlots = make(chan struct{}, maxConcurrentDownloads)
	// 饱和时必须立即拒绝；如果继续阻塞等待准入，goroutine 仍会无限积压。
	downloadJobs = make(chan struct{}, maxConcurrentDownloads+maxQueuedDownloads)
)

var errDownloadQueueFull = errors.New("too many active or queued downloads")

var httpClient = &http.Client{
	Timeout:       downloadTimeout,
	CheckRedirect: checkHTTPSRedirect,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	},
}

// ValidateUpstream 校验上游地址，禁止明文 HTTP。
func ValidateUpstream(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("only HTTPS upstream is supported")
	}
	return nil
}

func checkHTTPSRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if request.URL.Scheme != "https" {
		return errors.New("refusing HTTP redirect")
	}
	return nil
}

// DownLoadFile 从 rawURL 下载内容存到 filepath。
//
// 先写同目录下的临时文件、校验长度、再 rename，保证 filepath 在任何时刻
// 要么不存在、要么内容完整：并发请求同一符号不会互相截断，进程中途被杀
// 也不会留下会被后续请求当成有效缓存的残缺文件。
func DownLoadFile(rawURL string, filepath string) error {
	// 独立于客户端请求：共享回源继续完成，但总期限从排队前开始计算。
	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()
	return downloadFile(ctx, rawURL, filepath)
}

func downloadFile(ctx context.Context, rawURL string, filepath string) error {
	if err := ValidateUpstream(rawURL); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}

	select {
	case downloadJobs <- struct{}{}:
		defer func() { <-downloadJobs }()
	default:
		return errDownloadQueueFull
	}

	select {
	case downloadSlots <- struct{}{}:
		defer func() { <-downloadSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}

	res, err := httpClient.Do(request)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != 200 {
		return errors.New("file not exist")
	}

	dir := path.Dir(filepath)
	// 0755：目录缺少执行位时，非 root 进程无法在其中创建文件。
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	cleanStaleTemps(dir)

	// 临时文件必须和目标同目录，否则 rename 可能跨文件系统而失去原子性。
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// rename 成功后这次 Remove 会失败，无副作用；失败路径上则负责清理。
	defer os.Remove(tmpName)

	n, err := io.Copy(tmp, res.Body)
	if err != nil {
		tmp.Close()
		return err
	}
	// 空响应不是有效符号，不能让它成为长期缓存。
	if n == 0 {
		tmp.Close()
		return errors.New("empty response from upstream")
	}
	// 上游给了 Content-Length 却没发够，说明是截断的响应，不能入缓存。
	if res.ContentLength >= 0 && n != res.ContentLength {
		tmp.Close()
		return errors.New("short read from upstream")
	}
	if err := tmp.Chmod(cacheFileMode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	return os.Rename(tmpName, filepath)
}

// cleanStaleTemps 清掉进程被强杀时遗留在该目录里的下载临时文件。
// 只扫描当前符号自己的目录（通常只有一两个条目），代价可以忽略。
func cleanStaleTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), tempPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < tempFileTTL {
			continue
		}
		os.Remove(path.Join(dir, e.Name()))
	}
}
