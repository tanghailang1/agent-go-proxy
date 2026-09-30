package main

import "strings"

const openAIRefreshFailureTag = "登录失败"

// isOpenAIAccountBanned 判断标签是否包含封禁标记(如"封了"、"已封"、"Codex封禁"等)。
func isOpenAIAccountBanned(tags string) bool {
	return strings.Contains(tags, "封")
}

// splitOpenAITags 分割并清洗标签列表(去重、去除空串)。
func splitOpenAITags(value string) []string {
	var tags []string
	seen := make(map[string]struct{})
	for _, tag := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == '\r'
	}) {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		if _, exists := seen[tag]; exists {
			continue
		}
		seen[tag] = struct{}{}
		tags = append(tags, tag)
	}
	return tags
}

// removeOpenAIAccountTag 从标签列表中移除指定标签(严格按标签项匹配)。
func removeOpenAIAccountTag(tags, target string) string {
	parts := splitOpenAITags(tags)
	filtered := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != target {
			filtered = append(filtered, p)
		}
	}
	return strings.Join(filtered, ",")
}

func mergeOpenAIAccountTags(existing, additions string) string {
	// 如果已有标签包含「封」，且要追加的是「登录失败」，则无需追加；并顺便清理已存在的「登录失败」
	if isOpenAIAccountBanned(existing) {
		additionsList := splitOpenAITags(additions)
		cleanAdditions := make([]string, 0, len(additionsList))
		for _, a := range additionsList {
			if a != openAIRefreshFailureTag {
				cleanAdditions = append(cleanAdditions, a)
			}
		}
		existingClean := removeOpenAIAccountTag(existing, openAIRefreshFailureTag)
		if len(cleanAdditions) == 0 {
			return existingClean
		}
		additions = strings.Join(cleanAdditions, ",")
		existing = existingClean
	}

	seen := make(map[string]struct{})
	tags := make([]string, 0)
	add := func(value string) {
		for _, tag := range splitOpenAITags(value) {
			if _, exists := seen[tag]; exists {
				continue
			}
			seen[tag] = struct{}{}
			tags = append(tags, tag)
		}
	}
	add(existing)
	add(additions)
	return strings.Join(tags, ",")
}
