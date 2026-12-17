package perf_metrics_setting

import "github.com/QuantumNous/new-api/setting/config"

type PerfMetricsSetting struct {
	Enabled       bool   `json:"enabled"`
	FlushInterval int    `json:"flush_interval"`
	BucketTime    string `json:"bucket_time"`
	RetentionDays int    `json:"retention_days"`
}

var perfMetricsSetting = PerfMetricsSetting{
	Enabled:       true,
	FlushInterval: 5,
	BucketTime:    "hour",
	RetentionDays: 0,
}

var loadPerfMetricsSetting = config.RegisterSnapshot("perf_metrics_setting", &perfMetricsSetting, nil)

func GetSetting() PerfMetricsSetting {
	return *loadPerfMetricsSetting()
}

func GetBucketSeconds() int64 {
	switch loadPerfMetricsSetting().BucketTime {
	case "minute":
		return 60
	case "5min":
		return 300
	case "hour":
		return 3600
	default:
		return 3600
	}
}

func GetFlushIntervalMinutes() int {
	perfMetricsSetting := loadPerfMetricsSetting()
	if perfMetricsSetting.FlushInterval < 1 {
		return 1
	}
	return perfMetricsSetting.FlushInterval
}
