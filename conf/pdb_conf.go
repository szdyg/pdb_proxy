package conf

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	PdbDir                string
	PdbServer             string
	ServerPort            string
	PdbCacheMaxSize       int64
	PdbCacheCleanInterval time.Duration
)

func init() {

	PdbDir = GetStrEnvWithDefault("PDB_DIR", "/pdb")
	// 去掉尾部斜杠，避免拼接时产生 //
	PdbServer = strings.TrimRight(GetStrEnvWithDefault("PDB_SERVER", "https://msdl.microsoft.com/download/symbols"), "/")
	ServerPort = GetStrEnvWithDefault("SERVER_PORT", "0.0.0.0:9000")
	PdbCacheMaxSize = getByteSizeEnvWithDefault("PDB_CACHE_MAX_SIZE", "0")
	PdbCacheCleanInterval = getDayDurationEnvWithDefault("PDB_CACHE_CLEAN_INTERVAL", "")
}

// GetStrEnvWithDefault 获取字符串环境变量，如果未设置则返回默认值
func GetStrEnvWithDefault(key string, defaultValue string) string {
	val, exists := os.LookupEnv(key)
	if !exists {
		return defaultValue
	}
	return val
}

// 容量使用二进制单位，例如 100GB 表示 100 * 1024^3 字节；0 表示不限容量。
func parseByteSize(value string) (int64, error) {
	normalized := strings.ToUpper(strings.TrimSpace(value))
	multiplier := int64(1)
	for _, unit := range []struct {
		suffix     string
		multiplier int64
	}{
		{"TB", 1 << 40},
		{"GB", 1 << 30},
		{"MB", 1 << 20},
		{"KB", 1 << 10},
		{"B", 1},
	} {
		if strings.HasSuffix(normalized, unit.suffix) {
			multiplier = unit.multiplier
			normalized = strings.TrimSpace(strings.TrimSuffix(normalized, unit.suffix))
			break
		}
	}

	size, err := strconv.ParseInt(normalized, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("解析容量 %q：%w", value, err)
	}
	if size < 0 {
		return 0, fmt.Errorf("容量不能为负数：%q", value)
	}
	if size > (1<<63-1)/multiplier {
		return 0, fmt.Errorf("容量超出范围：%q", value)
	}
	return size * multiplier, nil
}

func getByteSizeEnvWithDefault(key string, defaultValue string) int64 {
	value, err := parseByteSize(GetStrEnvWithDefault(key, defaultValue))
	if err != nil {
		log.Fatalf("%s 配置错误：%v", key, err)
	}
	return value
}

// 清理周期为空时不定时清理，否则只接受整数天，例如 1d、7d。
func parseDayDuration(value string) (time.Duration, error) {
	const day = 24 * time.Hour
	if value == "" {
		return 0, nil
	}
	if !strings.HasSuffix(value, "d") {
		return 0, fmt.Errorf("清理周期必须使用整数天，例如 1d、7d：%q", value)
	}
	days, err := strconv.ParseInt(strings.TrimSuffix(value, "d"), 10, 64)
	if err != nil || days <= 0 {
		return 0, fmt.Errorf("清理周期必须使用正整数天，例如 1d、7d：%q", value)
	}
	if days > (1<<63-1)/int64(day) {
		return 0, fmt.Errorf("清理周期超出范围：%q", value)
	}
	return time.Duration(days) * day, nil
}

func getDayDurationEnvWithDefault(key string, defaultValue string) time.Duration {
	rawValue := GetStrEnvWithDefault(key, defaultValue)
	value, err := parseDayDuration(rawValue)
	if err != nil {
		log.Fatalf("%s 配置错误：%v", key, err)
	}
	return value
}
