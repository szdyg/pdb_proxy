package pdb

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type cacheEntry struct {
	path    string
	size    int64
	modTime time.Time
}

type cacheCleanupResult struct {
	deletedFiles  int
	freedSize     int64
	remainingSize int64
}

// RunCacheCleaner 会阻塞运行；maxSize 为 0 时不启用容量清理，interval 为 0 时仅执行启动清理。
func RunCacheCleaner(ctx context.Context, dir string, maxSize int64, interval time.Duration) {
	if maxSize == 0 {
		return
	}

	log.Printf("缓存容量清理已启用：上限 %d 字节，检查周期 %s", maxSize, interval)
	clean := func() {
		result, err := cleanCache(dir, maxSize)
		if err != nil {
			log.Printf("缓存清理未完成：%v", err)
		}
		if result.deletedFiles > 0 {
			log.Printf("缓存清理完成：删除 %d 个文件，释放 %d 字节，剩余 %d 字节",
				result.deletedFiles, result.freedSize, result.remainingSize)
		}
	}

	// 启动时先处理历史缓存，避免超过上限后还要等待一个完整周期。
	clean()
	if interval == 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			clean()
		case <-ctx.Done():
			return
		}
	}
}

func cleanCache(root string, maxSize int64) (cacheCleanupResult, error) {
	var result cacheCleanupResult
	var files []cacheEntry

	err := filepath.WalkDir(root, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || strings.HasPrefix(entry.Name(), tempPrefix) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			// 文件可能在扫描期间被另一个进程清理。
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, cacheEntry{path: filePath, size: info.Size(), modTime: info.ModTime()})
		result.remainingSize += info.Size()
		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return cacheCleanupResult{}, nil
		}
		return cacheCleanupResult{}, fmt.Errorf("扫描缓存目录：%w", err)
	}
	if result.remainingSize <= maxSize {
		return result, nil
	}

	// 相同修改时间按路径排序，保证多次运行的删除顺序稳定。
	sort.Slice(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].path < files[j].path
		}
		return files[i].modTime.Before(files[j].modTime)
	})

	var removeErrors []error
	for _, file := range files {
		if result.remainingSize <= maxSize {
			break
		}
		err := os.Remove(file.path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			removeErrors = append(removeErrors, fmt.Errorf("删除 %s：%w", file.path, err))
			continue
		}
		result.remainingSize -= file.size
		if err == nil {
			result.deletedFiles++
			result.freedSize += file.size
		}
	}
	return result, errors.Join(removeErrors...)
}
