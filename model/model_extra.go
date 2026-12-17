package model

func GetModelEnableGroups(modelName string) []string {
	// 确保缓存最新
	snapshot := loadPricing()

	if modelName == "" {
		return make([]string, 0)
	}

	groups, ok := snapshot.groups[modelName]
	if !ok {
		return make([]string, 0)
	}
	return groups
}

// GetModelQuotaTypes 返回指定模型的计费类型集合（来自缓存）
func GetModelQuotaTypes(modelName string) []int {
	snapshot := loadPricing()

	quota, ok := snapshot.quotaTypes[modelName]
	if !ok {
		return []int{}
	}
	return []int{quota}
}
