package main

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	registerCallsignPattern = regexp.MustCompile(`^[A-Z0-9]{5,6}$`)
	registerPhonePattern    = regexp.MustCompile(`^\d{11,}$`)
	registerMailPattern     = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
)

// registerLimit 未认证注册接口的单 IP 限频：每小时最多 10 次，防止上传接口被刷写满磁盘
var registerLimit = newRateLimiter(10, time.Hour)

func (j *jsonapi) httpRegisterList(w http.ResponseWriter, req *http.Request) {
	sethttphead(w)

	u, err := checktoken(w, req)
	if err != nil {
		return
	}

	if !checkrole(u, []string{"admin", "master"}) {
		w.Write(ResRightErr)
		return
	}

	result, _ := io.ReadAll(req.Body)

	req.Body.Close()

	stb := &query{}
	err = jsonextra.Unmarshal(result, &stb)

	if err != nil {
		log.Println("reg user list err :", err)
		w.Write(ResParmErr)
		return
	}

	emplist, total := selectReguser(queryToWhere("", *stb))

	if !checkrole(u, []string{"master"}) {
		for i := range emplist {
			emplist[i].Phone = maskPhone(emplist[i].Phone)
		}
	}

	rescode, _ := jsonextra.Marshal(emplist)

	respone := fmt.Sprintf(`{"code":20000,"data":{"total":%v,"items":%s}}`,
		total, rescode)

	w.Write([]byte(respone))

}

func (j *jsonapi) httpRegisterImage(w http.ResponseWriter, req *http.Request) {

	u, err := checktoken(w, req)
	if err != nil {
		return
	}

	if !checkrole(u, []string{"admin", "master"}) {

		w.Write(ResRightErr)
		return

	}

	result, _ := io.ReadAll(req.Body)

	stb := &query{}
	err = jsonextra.Unmarshal(result, &stb)

	if err != nil {
		log.Println("reg user list err :", err)
		w.Write(ResParmErr)
		return
	}

	// 只允许读取执照文件目录下的文件，防止客户端传入任意路径造成任意文件读取
	if conf.System.LicensePath == "" {
		http.Error(w, "License path not configured", http.StatusInternalServerError)
		return
	}

	baseDir, err := filepath.Abs(conf.System.LicensePath)
	if err != nil {
		http.Error(w, "Invalid license path", http.StatusInternalServerError)
		return
	}
	if resolved, err := filepath.EvalSymlinks(baseDir); err == nil {
		baseDir = resolved
	}

	absPath, err := filepath.Abs(stb.Path)
	if err != nil {
		http.Error(w, "Invalid image path", http.StatusBadRequest)
		return
	}

	// EvalSymlinks 解析符号链接得到真实路径，文件不存在时按未找到处理
	realPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}

	if !strings.HasPrefix(realPath, baseDir+string(os.PathSeparator)) {
		log.Println("register image path outside license dir rejected:", stb.Path)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// 检查文件是否存在并读取内容
	file, err := os.Open(realPath)
	if err != nil {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	defer file.Close()

	// 读取文件内容
	imageData, err := io.ReadAll(file)
	if err != nil {
		http.Error(w, "Failed to read file", http.StatusInternalServerError)
		return
	}

	// 将二进制数据转换为 Base64 编码
	base64Data := base64.StdEncoding.EncodeToString(imageData)

	// 构造 JSON 响应
	response := Response{
		Code:    20000,
		Message: "Image data retrieved successfully",
		Data:    base64Data,
	}

	// 设置响应头信息
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	// 返回 JSON 响应
	json.NewEncoder(w).Encode(response)

}

func (j *jsonapi) httpRegister(w http.ResponseWriter, r *http.Request) {

	sethttphead(w)

	if r.Method != http.MethodPost {
		http.Error(w, "Only POST method is allowed", http.StatusMethodNotAllowed)
		return
	}

	// 关闭本地注册：接口直接拒绝，小程序等客户端会收到该错误提示
	if conf.System.DisableRegister {
		writeJSONResponse(w, &Response{20001, "本平台已关闭本地注册，请使用统一认证平台账号或联系管理员", nil})
		return
	}

	// 未认证公开接口：限制单 IP 注册频率，防止被刷上传写满磁盘
	if !registerLimit.allow(clientIP(r)) {
		writeJSONResponse(w, &Response{20001, "操作过于频繁，请稍后再试", nil})
		return
	}

	// 限制上传文件的大小（这里限制为 10 MB）
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)

	// 解析表单数据（解析时会检查大小限制）
	if err := r.ParseMultipartForm(10 << 20); err != nil { // 这里的 10 << 20 同样是 10 MB 限制
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			writeJSONResponse(w, &Response{20001, "上传内容超过 10MB", nil})
		} else {
			log.Println("parse register multipart form failed:", err)
			writeJSONResponse(w, &Response{20001, "注册表单解析失败，请重新选择证件图片后再试", nil})
		}
		return
	}

	// 获取用户注册信息
	callsign := strings.ToUpper(strings.TrimSpace(r.FormValue("callsign")))
	name := strings.TrimSpace(r.FormValue("name"))
	phone := strings.TrimSpace(r.FormValue("phone"))
	address := strings.TrimSpace(r.FormValue("address"))
	mail := strings.TrimSpace(r.FormValue("mail"))
	password := r.FormValue("password")

	// 检查必填字段
	requiredFields := []struct {
		name  string
		value string
	}{
		{"呼号", callsign},
		{"姓名", name},
		{"手机号", phone},
		{"密码", password},
		{"地址", address},
		{"邮箱", mail},
	}
	for _, field := range requiredFields {
		if field.value == "" {
			writeJSONResponse(w, &Response{20001, "缺少参数：" + field.name, nil})
			return
		}
	}

	if !registerCallsignPattern.MatchString(callsign) {
		writeJSONResponse(w, &Response{20001, "呼号格式错误：需为 5-6 位大写字母或数字", nil})
		return
	}
	if !registerPhonePattern.MatchString(phone) {
		writeJSONResponse(w, &Response{20001, "手机号格式错误：需为 11 位以上数字", nil})
		return
	}
	if !registerMailPattern.MatchString(mail) {
		writeJSONResponse(w, &Response{20001, "邮箱格式错误", nil})
		return
	}

	var existingCallsign, existingPhone string
	err := db.QueryRow(
		`SELECT callsign, phone FROM users WHERE UPPER(callsign) = ? OR phone = ? LIMIT 1`,
		callsign, phone,
	).Scan(&existingCallsign, &existingPhone)
	if err == nil {
		if strings.EqualFold(existingCallsign, callsign) {
			writeJSONResponse(w, &Response{20001, "该呼号已注册", nil})
		} else {
			writeJSONResponse(w, &Response{20001, "该手机号已注册", nil})
		}
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		log.Println("check registered user failed:", err)
		writeJSONResponse(w, &Response{20001, "注册信息校验失败，请稍后重试", nil})
		return
	}

	err = db.QueryRow(
		`SELECT callsign, phone FROM registers WHERE UPPER(callsign) = ? OR phone = ? LIMIT 1`,
		callsign, phone,
	).Scan(&existingCallsign, &existingPhone)
	if err == nil {
		if strings.EqualFold(existingCallsign, callsign) {
			writeJSONResponse(w, &Response{20001, "该呼号已提交注册申请，请勿重复提交", nil})
		} else {
			writeJSONResponse(w, &Response{20001, "该手机号已提交注册申请，请勿重复提交", nil})
		}
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		log.Println("check pending register user failed:", err)
		writeJSONResponse(w, &Response{20001, "注册信息校验失败，请稍后重试", nil})
		return
	}

	// 创建上传目录（按年月分割）
	currentMonth := time.Now().Format("2006-01")
	uploadDir := filepath.Join(conf.System.LicensePath, currentMonth)
	if err := os.MkdirAll(uploadDir, 0o750); err != nil {
		w.Write(ResOpErr)
		return
	}

	// 保存文件路径
	var licensePath string

	// 处理上传的电台执照文件
	licenseFile, licenseHeader, err := r.FormFile("license")
	if errors.Is(err, http.ErrMissingFile) {
		writeJSONResponse(w, &Response{20001, "缺少参数：证件图片", nil})
		return
	}
	if err != nil {
		log.Println("read register license file failed:", err)
		writeJSONResponse(w, &Response{20001, "证件图片读取失败，请重新选择后再试", nil})
		return
	}
	defer licenseFile.Close()

	ext := strings.ToLower(filepath.Ext(licenseHeader.Filename))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
	default:
		writeJSONResponse(w, &Response{20001, "仅支持上传 jpg/jpeg/png/webp/gif 格式的证件图片", nil})
		return
	}
	head := make([]byte, 512)
	nHead, readErr := io.ReadFull(licenseFile, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		log.Println("read register license header failed:", readErr)
		writeJSONResponse(w, &Response{20001, "证件图片读取失败，请重新选择后再试", nil})
		return
	}
	head = head[:nHead]
	mimeType := http.DetectContentType(head)
	switch mimeType {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		writeJSONResponse(w, &Response{20001, "证件文件内容不是有效的图片格式", nil})
		return
	}

	licensePath = filepath.Join(uploadDir, callsign+"_license"+ext)
	if err := saveFile(io.MultiReader(bytes.NewReader(head), licenseFile), licensePath); err != nil {
		log.Println("save register license file failed:", err)
		writeJSONResponse(w, &Response{20001, "证件图片保存失败，请稍后重试", nil})
		return
	}

	reguser := &reguser{
		CallSign:    callsign,
		Name:        name,
		Phone:       phone,
		Address:     address,
		Mail:        mail,
		Password:    password,
		OpCertPath:  licensePath,
		LicensePath: licensePath,
		CreateTime:  time.Now().Format("2006-01-02 15:04:05"),
		UpdateTime:  time.Now().Format("2006-01-02 15:04:05"),
		Status:      1,
	}

	log.Printf("收到注册申请，呼号：%s", reguser.CallSign)

	err = createRegUser(reguser)

	if err != nil {
		_ = os.Remove(licensePath)
		log.Println("add reg user failed  , ", err)
		if strings.Contains(err.Error(), "UNIQUE constraint failed: registers.callsign") {
			writeJSONResponse(w, &Response{20001, "该呼号已提交注册申请，请勿重复提交", nil})
		} else {
			writeJSONResponse(w, &Response{20001, "注册信息保存失败，请稍后重试", nil})
		}
		return

	}

	// 返回注册成功信息
	w.Write(ResOK)
}

func (j *jsonapi) httpAddReg(w http.ResponseWriter, req *http.Request) {

	sethttphead(w)

	u, err := checktoken(w, req)
	if err != nil {
		return
	}

	if !checkrole(u, []string{"admin", "master"}) {
		w.Write(ResRightErr)
		return

	}

	result, _ := io.ReadAll(req.Body)

	req.Body.Close()

	stb := &reguser{}
	err = jsonextra.Unmarshal(result, &stb)

	if err != nil {
		log.Println("query err :", err)

		w.Write(ResParmErr)
		return

	}

	stb.Note = u.Name + u.CallSign

	err = addUserReg(req.Context(), stb)
	if err != nil {
		log.Println("area school add err :", err)
		//writeJSONResponse(w, &Response{20001,  "校区添加失败", nil))
		w.Write(ResOpErr)
		return
	}
	addOperatorLog(stb.Name+stb.CallSign+stb.Phone, "增加用户", u)

	//writeJSONResponse(w, &Response{20000, "校区添加成功", nil))
	w.Write(ResOK)

}

func (j *jsonapi) httpUpdateReg(w http.ResponseWriter, req *http.Request) {
	sethttphead(w)

	u, err := checktoken(w, req)
	if err != nil {
		return
	}

	if !checkrole(u, []string{"admin", "master"}) {

		w.Write(ResRightErr)
		return

	}

	result, _ := io.ReadAll(req.Body)

	req.Body.Close()

	stb := &reguser{}
	err = jsonextra.Unmarshal(result, &stb)

	if err != nil {
		log.Println("query err :", err)

		w.Write(ResParmErr)
		return

	}

	err = updateRegUser(stb)

	if err != nil {
		w.Write(ResOpErr)
		return

	}

	w.Write(ResOK)

}

func (j *jsonapi) httpDeleteRegUser(w http.ResponseWriter, req *http.Request) {
	sethttphead(w)

	u, err := checktoken(w, req)
	if err != nil {
		return
	}

	if !checkrole(u, []string{"admin", "master"}) {
		w.Write(ResRightErr)
		return

	}

	result, _ := io.ReadAll(req.Body)

	req.Body.Close()

	stb := &reguser{}
	err = jsonextra.Unmarshal(result, &stb)

	if err != nil {
		log.Println("user delete err :", err)
		w.Write(ResOpErr)
		return
	}

	deleteRegUser(stb)
	addOperatorLog(stb.CallSign, "用户删除成功", u)

	w.Write([]byte(`{"code":20000,"data":{"isok":0,"message":"用户删除成功"}}`))

}
