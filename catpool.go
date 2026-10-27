package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (p *proxyServer) handleCatPool(w http.ResponseWriter, r *http.Request) {
	if err := baseTemplate.ExecuteTemplate(w, "catpool", nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func catPoolDeviceFromRequest(r *http.Request) (CatPoolDevice, error) {
	var device CatPoolDevice
	if err := json.NewDecoder(r.Body).Decode(&device); err != nil {
		return device, errors.New("请求 JSON 无效")
	}
	device.Name = strings.TrimSpace(device.Name)
	device.BaseURL = strings.TrimRight(strings.TrimSpace(device.BaseURL), "/")
	device.Username = strings.TrimSpace(device.Username)
	if device.Name == "" {
		return device, errors.New("请填写设备名称")
	}
	parsed, err := url.ParseRequestURI(device.BaseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return device, errors.New("设备地址必须是完整的 http:// 或 https:// 地址")
	}
	return device, nil
}

func (p *proxyServer) handleAPICatPoolDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := p.store.ListCatPoolDevices(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for index := range devices {
		devices[index].Password = ""
	}
	writeJSON(w, map[string]any{"devices": devices}, nil)
}

func (p *proxyServer) handleAPICatPoolDeviceCreate(w http.ResponseWriter, r *http.Request) {
	device, err := catPoolDeviceFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id, err := p.store.CreateCatPoolDevice(r.Context(), device)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": id}, nil)
}

func (p *proxyServer) handleAPICatPoolDeviceUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "设备 ID 无效", http.StatusBadRequest)
		return
	}
	device, err := catPoolDeviceFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if device.Password == "" {
		existing, err := p.store.GetCatPoolDevice(r.Context(), id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "设备不存在", http.StatusNotFound)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		device.Password = existing.Password
	}
	if err := p.store.UpdateCatPoolDevice(r.Context(), id, device); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "设备不存在", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPICatPoolDeviceDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "设备 ID 无效", http.StatusBadRequest)
		return
	}
	if err := p.store.DeleteCatPoolDevice(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPICatPoolDeviceTest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "设备 ID 无效", http.StatusBadRequest)
		return
	}
	device, err := p.store.GetCatPoolDevice(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "设备不存在", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	client := &http.Client{Timeout: 8 * time.Second}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, device.BaseURL, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if device.Username != "" {
		request.SetBasicAuth(device.Username, device.Password)
	}
	response, err := client.Do(request)
	if err != nil {
		http.Error(w, "连接失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	writeJSON(w, map[string]any{"ok": response.StatusCode < 500, "status": response.StatusCode, "message": fmt.Sprintf("设备返回 HTTP %d", response.StatusCode)}, nil)
}

type catPoolNumberImport struct {
	DeviceID int64    `json:"device_id"`
	Country  string   `json:"country"`
	Rows     []string `json:"rows"`
}

type catPoolNumberStatusInput struct {
	Status string `json:"status"`
}

type catPoolNumberReasonInput struct {
	Reason string `json:"reason"`
}

type catPoolNumbersBatchInput struct {
	IDs    []int64 `json:"ids"`
	Status *string `json:"status,omitempty"`
	Reason *string `json:"reason,omitempty"`
}

type catPoolNumbersBatchDeleteInput struct {
	IDs []int64 `json:"ids"`
}

var catPoolCountries = map[string]struct {
	Name string
	Code string
}{
	"ghana": {"加纳", "233"}, "加纳": {"加纳", "233"},
	"egypt": {"埃及", "20"}, "埃及": {"埃及", "20"},
	"cameroon": {"喀麦隆", "237"}, "喀麦隆": {"喀麦隆", "237"},
	"zambia": {"赞比亚", "260"}, "赞比亚": {"赞比亚", "260"},
	"drc": {"刚果金", "243"}, "刚果金": {"刚果金", "243"}, "刚果民主共和国": {"刚果金", "243"},
	"tanzania": {"坦桑尼亚", "255"}, "坦桑尼亚": {"坦桑尼亚", "255"},
	"benin": {"贝宁", "229"}, "贝宁": {"贝宁", "229"},
}

var catPoolDeviceSlotRE = regexp.MustCompile(`(?i)(?:设备|device|port|端口)\s*[-—－_:]?\s*(\d{1,4}(?:\.[0-9]{1,2}|[A-H]))\b`)
var catPoolPrefixStripRE = regexp.MustCompile(`^(?i:(?:DEVICE|PORT|设备|端口)\s*[-—－_:]?\s*)+`)
var catPoolPhoneDigitsRE = regexp.MustCompile(`\d{8,14}`)

var catPoolCountryCodes = []struct {
	Name string
	Code string
}{
	{"加纳", "233"},
	{"喀麦隆", "237"},
	{"赞比亚", "260"},
	{"刚果金", "243"},
	{"坦桑尼亚", "255"},
	{"贝宁", "229"},
	{"埃及", "20"},
}

func detectCountryFromPhone(phone string) (name string, code string, ok bool) {
	phone = strings.TrimSpace(phone)
	var digits strings.Builder
	for _, char := range phone {
		if char >= '0' && char <= '9' {
			digits.WriteRune(char)
		}
	}
	num := digits.String()
	for _, item := range catPoolCountryCodes {
		if strings.HasPrefix(num, item.Code) {
			remain := len(num) - len(item.Code)
			if remain >= 8 && remain <= 10 {
				return item.Name, item.Code, true
			}
		}
	}
	return "", "", false
}

func isLikelyCatPoolSlot(s string) bool {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = catPoolPrefixStripRE.ReplaceAllString(s, "")
	return catPoolSlotNumericRE.MatchString(s) || catPoolSlotLetterRE.MatchString(s)
}

func isLikelyCatPoolPhone(s string) bool {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "+")
	if len(s) < 8 || len(s) > 15 {
		return false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func parseCatPoolImportRow(row string) (phone, slot string, ok bool) {
	row = strings.TrimSpace(row)
	if row == "" {
		return "", "", false
	}
	match := catPoolDeviceSlotRE.FindStringSubmatch(row)
	phoneMatch := catPoolPhoneDigitsRE.FindString(row)
	if len(match) == 2 && phoneMatch != "" {
		if idx := strings.Index(row, phoneMatch); idx > 0 && row[idx-1] == '+' {
			phoneMatch = "+" + phoneMatch
		}
		return phoneMatch, match[1], true
	}

	parts := strings.FieldsFunc(row, func(char rune) bool {
		return char == ',' || char == '，' || char == ';' || char == '；' || char == '\t' || char == '|'
	})
	if len(parts) == 1 {
		parts = strings.Fields(row)
	}

	if len(parts) >= 2 {
		p0 := strings.TrimSpace(parts[0])
		p1 := strings.TrimSpace(parts[1])

		p0Slot := isLikelyCatPoolSlot(p0)
		p1Slot := isLikelyCatPoolSlot(p1)
		p0Phone := isLikelyCatPoolPhone(p0)
		p1Phone := isLikelyCatPoolPhone(p1)

		if p0Slot && p1Phone {
			return p1, p0, true
		}
		if p0Phone && p1Slot {
			return p0, p1, true
		}
		if p0Slot && catPoolPhoneDigitsRE.MatchString(p1) {
			phoneVal := catPoolPhoneDigitsRE.FindString(p1)
			if idx := strings.Index(p1, phoneVal); idx > 0 && p1[idx-1] == '+' {
				phoneVal = "+" + phoneVal
			}
			return phoneVal, p0, true
		}
		if p1Slot && catPoolPhoneDigitsRE.MatchString(p0) {
			phoneVal := catPoolPhoneDigitsRE.FindString(p0)
			if idx := strings.Index(p0, phoneVal); idx > 0 && p0[idx-1] == '+' {
				phoneVal = "+" + phoneVal
			}
			return phoneVal, p1, true
		}
		if len(parts) == 2 {
			if p1Phone && !p0Phone {
				return p1, p0, true
			}
			return p0, p1, true
		}
	}

	tokens := strings.Fields(row)
	var foundSlot, foundPhone string
	for _, tok := range tokens {
		tokClean := strings.Trim(tok, ",;，；|()（）[]【】\"'")
		if foundSlot == "" && isLikelyCatPoolSlot(tokClean) {
			foundSlot = tokClean
		} else if foundPhone == "" && (isLikelyCatPoolPhone(tokClean) || catPoolPhoneDigitsRE.MatchString(tokClean)) {
			if isLikelyCatPoolPhone(tokClean) {
				foundPhone = tokClean
			} else {
				phoneVal := catPoolPhoneDigitsRE.FindString(tokClean)
				if idx := strings.Index(tokClean, phoneVal); idx > 0 && tokClean[idx-1] == '+' {
					phoneVal = "+" + phoneVal
				}
				foundPhone = phoneVal
			}
		}
	}
	if foundSlot != "" && foundPhone != "" {
		return foundPhone, foundSlot, true
	}

	return "", "", false
}

func normalizeCatPoolStoredSlot(slot string) string {
	slot = strings.ToUpper(strings.TrimSpace(slot))
	slot = strings.ReplaceAll(slot, " ", "")
	slot = strings.ReplaceAll(slot, "\r", "")
	slot = strings.ReplaceAll(slot, "\n", "")
	slot = catPoolPrefixStripRE.ReplaceAllString(slot, "")
	if match := catPoolSlotLetterRE.FindStringSubmatch(slot); len(match) == 3 {
		if num, err := strconv.Atoi(match[1]); err == nil {
			return fmt.Sprintf("%02d%s", num, match[2])
		}
		return match[1] + match[2]
	}
	if match := catPoolSlotNumericRE.FindStringSubmatch(slot); len(match) == 3 {
		prefix, prefixErr := strconv.Atoi(match[1])
		value, valueErr := strconv.Atoi(match[2])
		if prefixErr == nil && valueErr == nil && value >= 1 && value <= 8 {
			return fmt.Sprintf("%02d%c", prefix, 'A'+rune(value-1))
		}
	}
	return slot
}

func normalizeCatPoolPhone(phone, country string) (string, string, error) {
	info, ok := catPoolCountries[strings.ToLower(strings.TrimSpace(country))]
	if !ok {
		if name, code, detected := detectCountryFromPhone(phone); detected {
			info = struct {
				Name string
				Code string
			}{Name: name, Code: code}
			ok = true
		}
	}
	if !ok {
		return "", "", errors.New("请选择支持的国家")
	}
	var digits strings.Builder
	for _, char := range strings.TrimSpace(phone) {
		if char >= '0' && char <= '9' {
			digits.WriteRune(char)
		}
	}
	number := digits.String()
	if (strings.HasPrefix(strings.TrimSpace(phone), "+") && strings.HasPrefix(number, info.Code)) ||
		(len(number) > 10 && strings.HasPrefix(number, info.Code) && len(number)-len(info.Code) <= 10) {
		number = strings.TrimPrefix(number, info.Code)
	} else {
		number = strings.TrimPrefix(number, "0")
	}
	if len(number) < 8 || len(number) > 10 {
		return "", "", fmt.Errorf("手机号应为 8 至 10 位数字，当前为 %d 位", len(number))
	}
	return "+" + info.Code + number, info.Name, nil
}

func (p *proxyServer) handleAPICatPoolNumbers(w http.ResponseWriter, r *http.Request) {
	deviceID, _ := strconv.ParseInt(r.URL.Query().Get("device_id"), 10, 64)
	numbers, err := p.store.ListCatPoolNumbers(r.Context(), deviceID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"numbers": numbers}, nil)
}

func (p *proxyServer) handleAPICatPoolNumbersImport(w http.ResponseWriter, r *http.Request) {
	var input catPoolNumberImport
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "请求 JSON 无效", http.StatusBadRequest)
		return
	}
	if input.DeviceID <= 0 {
		http.Error(w, "请选择设备", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(input.Country) != "" {
		if _, _, err := normalizeCatPoolPhone("123456789", input.Country); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	numbers := make([]CatPoolNumber, 0, len(input.Rows))
	failures := []string{}
	seenPhone, seenSlot := map[string]bool{}, map[string]bool{}
	for line, row := range input.Rows {
		phoneRaw, slotRaw, parsed := parseCatPoolImportRow(row)
		if strings.TrimSpace(row) == "" {
			continue
		}
		if !parsed {
			failures = append(failures, fmt.Sprintf("第 %d 行：格式无法识别（支持 卡槽 手机号、手机号,卡槽 等）", line+1))
			continue
		}
		phone, country, phoneErr := normalizeCatPoolPhone(phoneRaw, input.Country)
		if phoneErr != nil {
			failures = append(failures, fmt.Sprintf("第 %d 行：%s", line+1, phoneErr))
			continue
		}
		slot := normalizeCatPoolStoredSlot(slotRaw)
		if slot == "" {
			failures = append(failures, fmt.Sprintf("第 %d 行：卡槽不能为空", line+1))
			continue
		}
		if seenPhone[phone] {
			failures = append(failures, fmt.Sprintf("第 %d 行：手机号在本次导入中重复", line+1))
			continue
		}
		// 本次导入的号码都会以“未使用”状态写入；同一批次的重复卡槽保留第一条。
		if seenSlot[slot] {
			failures = append(failures, fmt.Sprintf("第 %d 行：卡槽在本次导入中已被未使用号码占用", line+1))
			continue
		}
		seenPhone[phone], seenSlot[slot] = true, true
		numbers = append(numbers, CatPoolNumber{Phone: phone, Slot: slot, Country: country, Enabled: true})
	}
	if len(numbers) == 0 {
		writeJSON(w, map[string]any{"ok": true, "count": 0, "failed": len(failures), "failures": failures}, nil)
		return
	}
	count, storeFailures, err := p.store.UpsertCatPoolNumbers(r.Context(), input.DeviceID, numbers)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	failures = append(failures, storeFailures...)
	writeJSON(w, map[string]any{"ok": true, "count": count, "failed": len(failures), "failures": failures}, nil)
}

func (p *proxyServer) handleAPICatPoolNumberStatus(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "号码 ID 无效", http.StatusBadRequest)
		return
	}
	var input catPoolNumberStatusInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "请求 JSON 无效", http.StatusBadRequest)
		return
	}
	if err := p.store.UpdateCatPoolNumberStatus(r.Context(), id, input.Status); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPICatPoolNumberReason(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "号码 ID 无效", http.StatusBadRequest)
		return
	}
	var input catPoolNumberReasonInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "请求 JSON 无效", http.StatusBadRequest)
		return
	}
	if err := p.store.UpdateCatPoolNumberReason(r.Context(), id, input.Reason); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPICatPoolNumbersBatch(w http.ResponseWriter, r *http.Request) {
	var input catPoolNumbersBatchInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "请求 JSON 无效", http.StatusBadRequest)
		return
	}
	if len(input.IDs) == 0 {
		http.Error(w, "请选择至少一个号码", http.StatusBadRequest)
		return
	}
	if err := p.store.BatchUpdateCatPoolNumbers(r.Context(), input.IDs, input.Status, input.Reason); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "count": len(input.IDs)}, nil)
}

func (p *proxyServer) handleAPICatPoolNumbersBatchDelete(w http.ResponseWriter, r *http.Request) {
	var input catPoolNumbersBatchDeleteInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "请求 JSON 无效", http.StatusBadRequest)
		return
	}
	if len(input.IDs) == 0 {
		http.Error(w, "请选择至少一个号码", http.StatusBadRequest)
		return
	}
	if err := p.store.BatchDeleteCatPoolNumbers(r.Context(), input.IDs); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "count": len(input.IDs)}, nil)
}

func (p *proxyServer) handleAPICatPoolNumberDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "号码 ID 无效", http.StatusBadRequest)
		return
	}
	if err := p.store.DeleteCatPoolNumber(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPICatPoolDeviceSMS(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "设备 ID 无效", http.StatusBadRequest)
		return
	}
	device, err := p.store.GetCatPoolDevice(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "设备不存在", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	messages, err := catPoolTestInbox(device)
	if err != nil {
		http.Error(w, "读取测试设备短信失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "messages": messages}, nil)
}

func (p *proxyServer) handleAPICatPoolDeviceLogin(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "设备 ID 无效", http.StatusBadRequest)
		return
	}
	device, err := p.store.GetCatPoolDevice(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "设备不存在", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cookies, expiresAt, err := catPoolLogin(device)
	if err != nil {
		http.Error(w, "登录测试设备失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	if err := p.store.UpdateCatPoolDeviceSession(r.Context(), id, cookies, expiresAt); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "auth_expires_at": expiresAt, "message": "登录成功；会话有效期内读取短信无需重复登录"}, nil)
}
