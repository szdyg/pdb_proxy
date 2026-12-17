package pdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"pdb_proxy/conf"
)

const (
	testPdbName = "test.pdb"
	testPdbHash = "ABC12345"
)

func TestDownLoadFileRejectsEmptyResponse(t *testing.T) {
	upstream := newTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	target := path.Join(t.TempDir(), testPdbName)
	if err := DownLoadFile(upstream.URL, target); err == nil {
		t.Fatal("空响应应返回错误")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("空响应不应写入缓存，Stat 错误：%v", err)
	}
}

func TestDownLoadFileRejectsHTTP(t *testing.T) {
	target := path.Join(t.TempDir(), testPdbName)
	if err := DownLoadFile("http://upstream/test.pdb", target); err == nil {
		t.Fatal("明文 HTTP 上游应被拒绝")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("拒绝 HTTP 后不应写入缓存，Stat 错误：%v", err)
	}
}

func TestDownLoadFileRejectsHTTPRedirect(t *testing.T) {
	var insecureCalls atomic.Int32
	insecure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		insecureCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer insecure.Close()
	upstream := newTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, insecure.URL, http.StatusFound)
	}))

	target := path.Join(t.TempDir(), testPdbName)
	if err := DownLoadFile(upstream.URL, target); err == nil {
		t.Fatal("重定向到明文 HTTP 应被拒绝")
	}
	if calls := insecureCalls.Load(); calls != 0 {
		t.Fatalf("HTTP 重定向目标被请求了 %d 次", calls)
	}
}

func TestPdbQueryReplacesEmptyCache(t *testing.T) {
	payload := []byte("valid symbol payload")
	upstream := newTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+testPdbName+"/"+testPdbHash+"/"+testPdbName {
			t.Errorf("回源路径错误：%s", r.URL.Path)
		}
		_, _ = w.Write(payload)
	}))
	cacheDir := configureTestCache(t, upstream.URL)

	target := path.Join(cacheDir, testPdbName, testPdbHash, testPdbName)
	if err := os.MkdirAll(path.Dir(target), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, nil, 0644); err != nil {
		t.Fatal(err)
	}

	c, recorder := newQueryContext(httptest.NewRequest(http.MethodGet, "/"+testPdbName, nil))
	PdbQuery(c)

	if recorder.Code != http.StatusOK || !bytes.Equal(recorder.Body.Bytes(), payload) {
		t.Fatalf("缓存修复后的响应错误：status=%d body=%q", recorder.Code, recorder.Body.Bytes())
	}
	cached, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cached, payload) {
		t.Fatalf("磁盘缓存未更新：%q", cached)
	}
}

func TestPdbQueryReleasesCanceledWaiter(t *testing.T) {
	payload := []byte("shared download payload")
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	upstream := newTestUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		startOnce.Do(func() { close(started) })
		<-release
		_, _ = w.Write(payload)
	}))
	var releaseOnce sync.Once
	releaseDownload := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseDownload)
	configureTestCache(t, upstream.URL)

	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/"+testPdbName, nil).WithContext(ctx)
	c, _ := newQueryContext(request)
	done := make(chan struct{})
	go func() {
		PdbQuery(c)
		close(done)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		releaseDownload()
		t.Fatal("回源未开始")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		releaseDownload()
		<-done
		t.Fatal("客户端取消后，请求处理仍未退出")
	}

	// 共享下载应继续；第二个请求复用其缓存，不应再发起回源。
	releaseDownload()
	second, recorder := newQueryContext(httptest.NewRequest(http.MethodGet, "/"+testPdbName, nil))
	PdbQuery(second)
	if recorder.Code != http.StatusOK || !bytes.Equal(recorder.Body.Bytes(), payload) {
		t.Fatalf("共享下载未正确写入缓存：status=%d body=%q", recorder.Code, recorder.Body.Bytes())
	}
}

func TestPdbQueryRejectsWhenDownloadQueueFull(t *testing.T) {
	transport := &blockingTransport{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	close(transport.release)
	oldClient := httpClient
	httpClient = &http.Client{Transport: transport}
	t.Cleanup(func() { httpClient = oldClient })
	configureTestCache(t, "https://upstream")

	for range cap(downloadJobs) {
		downloadJobs <- struct{}{}
	}
	t.Cleanup(func() { drainTokens(downloadJobs) })

	c, recorder := newQueryContext(httptest.NewRequest(http.MethodGet, "/"+testPdbName, nil))
	PdbQuery(c)

	if c.Writer.Status() != http.StatusNotFound || recorder.Body.Len() != 0 {
		t.Fatalf("队列饱和响应错误：status=%d body=%q", c.Writer.Status(), recorder.Body.Bytes())
	}
	if len(transport.started) != 0 {
		t.Fatal("队列饱和时仍发起了回源请求")
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestDownLoadFileTimeoutIncludesQueueWait(t *testing.T) {
	for range cap(downloadSlots) {
		downloadSlots <- struct{}{}
	}
	releaseSlots := time.AfterFunc(time.Second, func() { drainTokens(downloadSlots) })
	t.Cleanup(func() {
		releaseSlots.Stop()
		drainTokens(downloadSlots)
	})

	transport := &blockingTransport{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	close(transport.release)
	oldClient := httpClient
	httpClient = &http.Client{Transport: transport}
	t.Cleanup(func() { httpClient = oldClient })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := downloadFile(ctx, "https://upstream/test", path.Join(t.TempDir(), testPdbName))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("排队未受总期限约束：error = %v", err)
	}
	if len(transport.started) != 0 {
		t.Fatal("排队超时后仍发起了回源请求")
	}
}

func TestDownLoadFileLimitsConcurrency(t *testing.T) {
	total := maxConcurrentDownloads + 4
	transport := &blockingTransport{
		started: make(chan struct{}, total),
		release: make(chan struct{}),
	}
	oldClient := httpClient
	httpClient = &http.Client{Transport: transport}
	t.Cleanup(func() { httpClient = oldClient })
	var releaseOnce sync.Once
	releaseDownloads := func() { releaseOnce.Do(func() { close(transport.release) }) }
	t.Cleanup(releaseDownloads)

	var ready sync.WaitGroup
	ready.Add(total)
	begin := make(chan struct{})
	errs := make(chan error, total)
	cacheDir := t.TempDir()
	for i := range total {
		go func(i int) {
			ready.Done()
			<-begin
			target := path.Join(cacheDir, fmt.Sprintf("%d.pdb", i))
			errs <- DownLoadFile(fmt.Sprintf("https://upstream/%d", i), target)
		}(i)
	}
	ready.Wait()
	close(begin)

	timer := time.NewTimer(2 * time.Second)
	for range maxConcurrentDownloads {
		select {
		case <-transport.started:
		case <-timer.C:
			releaseDownloads()
			t.Fatal("活动回源数未达到并发上限")
		}
	}
	timer.Stop()

	extraStarted := false
	select {
	case <-transport.started:
		extraStarted = true
	case <-time.After(100 * time.Millisecond):
	}
	releaseDownloads()
	for range total {
		if err := <-errs; err != nil {
			t.Errorf("下载失败：%v", err)
		}
	}
	if extraStarted {
		t.Fatalf("活动回源数超过上限 %d", maxConcurrentDownloads)
	}
}

func drainTokens(tokens chan struct{}) {
	for {
		select {
		case <-tokens:
		default:
			return
		}
	}
}

type blockingTransport struct {
	started chan struct{}
	release chan struct{}
}

func (t *blockingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.started <- struct{}{}
	<-t.release
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        make(http.Header),
		Body:          io.NopCloser(bytes.NewReader([]byte("pdb"))),
		ContentLength: 3,
		Request:       request,
	}, nil
}

func newTestUpstream(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	upstream := httptest.NewTLSServer(handler)
	t.Cleanup(upstream.Close)
	oldClient := httpClient
	client := upstream.Client()
	client.Timeout = downloadTimeout
	client.CheckRedirect = checkHTTPSRedirect
	httpClient = client
	t.Cleanup(func() { httpClient = oldClient })
	return upstream
}

func configureTestCache(t *testing.T, upstreamURL string) string {
	t.Helper()
	oldDir, oldServer := conf.PdbDir, conf.PdbServer
	cacheDir := t.TempDir()
	conf.PdbDir, conf.PdbServer = cacheDir, upstreamURL
	t.Cleanup(func() {
		conf.PdbDir, conf.PdbServer = oldDir, oldServer
	})
	return cacheDir
}

func newQueryContext(request *http.Request) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = request
	c.Params = []gin.Param{{Key: "pdbname", Value: testPdbName}, {Key: "pdbhash", Value: testPdbHash}}
	return c, recorder
}
