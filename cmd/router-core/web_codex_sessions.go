package main

import (
	"errors"
	"sort"
	"strings"
	"time"
)

const (
	webCodexSessionPageDefault = 50
	webCodexSessionPageLimit   = 100
	webCodexSessionOffsetLimit = 1000000
)

type webCodexSessionQuery struct {
	Query              string   `json:"query"`
	Statuses           []string `json:"statuses"`
	Results            []string `json:"results"`
	LiveOnly           bool     `json:"liveOnly"`
	Deletion           string   `json:"deletion"`
	Projects           []string `json:"projects"`
	Accounts           []int    `json:"accounts"`
	Models             []string `json:"models"`
	From               string   `json:"from"`
	To                 string   `json:"to"`
	CompletedDeletable bool     `json:"completedDeletable"`
	Sort               string   `json:"sort"`
	Offset             int      `json:"offset"`
	Limit              int      `json:"limit"`

	fromTime int64
	toTime   int64
}

func webCodexParseSessionQuery(query webCodexSessionQuery) (webCodexSessionQuery, error) {
	if len(query.Query) > 160 || len(query.Statuses) > 8 || len(query.Results) > 8 || len(query.Projects) > 100 || len(query.Accounts) > webCodexAccountLimit || len(query.Models) > 100 || query.Offset < 0 || query.Offset > webCodexSessionOffsetLimit || query.Limit < 0 || query.Limit > webCodexSessionPageLimit {
		return query, errors.New("会话筛选条件无效")
	}
	for _, status := range query.Statuses {
		if !webCodexSessionOneOf(status, []string{"managed", "open", "idle", "child-active", "unknown"}) {
			return query, errors.New("会话状态筛选无效")
		}
	}
	for _, result := range query.Results {
		if !webCodexSessionOneOf(result, []string{"running", "completed", "stopped", "failed", "unknown"}) {
			return query, errors.New("会话结果筛选无效")
		}
	}
	if query.Deletion != "" && query.Deletion != "eligible" && query.Deletion != "blocked" {
		return query, errors.New("删除资格筛选无效")
	}
	if query.Sort == "" {
		query.Sort = "recent"
	}
	if !webCodexSessionOneOf(query.Sort, []string{"recent", "created", "token", "duration"}) {
		return query, errors.New("会话排序条件无效")
	}
	if query.From != "" {
		date, err := time.ParseInLocation("2006-01-02", query.From, time.Local)
		if err != nil {
			return query, errors.New("开始日期无效")
		}
		query.fromTime = date.Unix()
	}
	if query.To != "" {
		date, err := time.ParseInLocation("2006-01-02", query.To, time.Local)
		if err != nil {
			return query, errors.New("结束日期无效")
		}
		query.toTime = date.AddDate(0, 0, 1).Unix()
	}
	if query.fromTime != 0 && query.toTime != 0 && query.fromTime >= query.toTime {
		return query, errors.New("开始日期必须早于结束日期")
	}
	return query, nil
}

func webCodexSessionOneOf(value string, allowed []string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func (query webCodexSessionQuery) matches(row M) bool {
	search := strings.ToLower(strings.TrimSpace(query.Query))
	if search != "" {
		fields := []string{str(row["project"]), str(row["model"]), str(row["source"]), "#" + str(row["account"]), str(row["id"])}
		found := false
		for _, field := range fields {
			if strings.Contains(strings.ToLower(field), search) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(query.Statuses) > 0 && !webCodexContains(query.Statuses, str(row["status"])) {
		return false
	}
	if query.LiveOnly && !webCodexContains([]string{"managed", "open", "child-active"}, str(row["status"])) {
		return false
	}
	if len(query.Results) > 0 && !webCodexContains(query.Results, str(row["result"])) {
		return false
	}
	if query.Deletion == "eligible" && row["canDelete"] != true || query.Deletion == "blocked" && row["canDelete"] == true {
		return false
	}
	if query.CompletedDeletable && (row["result"] != "completed" || row["canDelete"] != true) {
		return false
	}
	if len(query.Projects) > 0 && !webCodexContains(query.Projects, str(row["project"])) {
		return false
	}
	if len(query.Models) > 0 && !webCodexContains(query.Models, str(row["model"])) {
		return false
	}
	if len(query.Accounts) > 0 {
		found := false
		for _, account := range query.Accounts {
			if int(num(row["account"])) == account {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	created := int64(num(row["created"]))
	if query.fromTime > 0 && created < query.fromTime || query.toTime > 0 && created >= query.toTime {
		return false
	}
	return true
}

func webCodexContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func webCodexSortSessionRows(rows []M, sortBy string) {
	sort.SliceStable(rows, func(i, j int) bool { return webCodexSessionLess(rows[i], rows[j], sortBy) })
}

func webCodexSessionLess(left, right M, sortBy string) bool {
	if sortBy == "" || sortBy == "recent" {
		leftActive := webCodexContains([]string{"managed", "open", "child-active"}, str(left["status"]))
		rightActive := webCodexContains([]string{"managed", "open", "child-active"}, str(right["status"]))
		if leftActive != rightActive {
			return leftActive
		}
	}
	var a, b int64
	switch sortBy {
	case "created":
		a, b = int64(num(left["created"])), int64(num(right["created"]))
	case "token":
		a, b = int64(num(obj(left["progress"])["tokens"])), int64(num(obj(right["progress"])["tokens"]))
	case "duration":
		a, b = int64(num(left["duration"])), int64(num(right["duration"]))
	default:
		a, b = int64(num(left["updated"])), int64(num(right["updated"]))
	}
	if a != b {
		return a > b
	}
	if int64(num(left["updated"])) != int64(num(right["updated"])) {
		return num(left["updated"]) > num(right["updated"])
	}
	if int(num(left["account"])) != int(num(right["account"])) {
		return num(left["account"]) < num(right["account"])
	}
	return str(left["id"]) < str(right["id"])
}

func webCodexSortedStrings(values map[string]bool) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}

func webCodexSortedInts(values map[int]bool) []int {
	result := make([]int, 0, len(values))
	for value := range values {
		if value > 0 {
			result = append(result, value)
		}
	}
	sort.Ints(result)
	return result
}
