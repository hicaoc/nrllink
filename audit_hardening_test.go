package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOIDCPrivilegedAccountCannotFallbackToVirtualLogin(t *testing.T) {
	setupUserAuthTestDB(t)
	if _, err := db.Exec(`ALTER TABLE users ADD COLUMN oidc_sub TEXT DEFAULT ''`); err != nil {
		t.Fatal(err)
	}
	insertUserAuthTestUser(t, 1, "BG1ADM", "Admin User", "admin", "secret")

	oldConf := conf.OIDC
	conf.OIDC.Enabled = true
	conf.OIDC.Issuer = "https://idp.example.com"
	conf.OIDC.ClientID = "nrl"
	conf.OIDC.RedirectURL = "https://nrl.example.com/callback"
	conf.OIDC.AutoProvision = false
	conf.OIDC.VirtualLogin = true
	t.Cleanup(func() { conf.OIDC = oldConf })

	info := &oidcUserInfo{Sub: "bg1adm", Callsign: "BG1ADM", Name: "Attacker"}
	_, err := matchOrCreateOIDCUser(info)
	if !errors.Is(err, errOIDCPrivilegedAccount) {
		t.Fatalf("matchOrCreateOIDCUser err = %v, want errOIDCPrivilegedAccount", err)
	}

	// 虚拟会话 / 长期 token 同样不得绕过特权账号绑定拦截
	claims := &Claims{
		Username:    "BG1ADM",
		OIDCVirtual: true,
		OIDCSub:     "bg1adm",
		Roles:       []string{"ham"},
	}
	if _, err := userFromTokenClaims(claims); !errors.Is(err, errOIDCPrivilegedAccount) {
		t.Fatalf("userFromTokenClaims err = %v, want errOIDCPrivilegedAccount", err)
	}

	// 即便内存中已缓存本地管理员，newVirtualOIDCUserFromInfo 也绝不可返回本地管理员实例
	localAdmin := &userinfo{ID: 1, CallSign: "BG1ADM", Roles: []string{"admin"}, Status: 1}
	localAdmin.userinit()
	userlist.Store("BG1ADM", localAdmin)
	t.Cleanup(func() { userlist.Delete("BG1ADM") })

	v := newVirtualOIDCUserFromInfo(info)
	if !v.OIDCVirtual || checkrole(v, []string{"admin", "master"}) {
		t.Fatalf("newVirtualOIDCUserFromInfo returned privileged/non-virtual user: %+v", v)
	}
}

func TestOIDCMiniProgramJumpEscapesHTML(t *testing.T) {
	rec := httptest.NewRecorder()
	oidcMiniProgramJump(rec, "/pages/login/login?oidc_error=x", `<script>alert(1)</script>`)
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatalf("unescaped XSS payload in HTML response: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("expected HTML-escaped payload, got: %s", body)
	}
}

func TestMasterRoleCommaInjectionAndPrivilegeEscalationBlocked(t *testing.T) {
	setupUserAuthTestDB(t)
	insertUserAuthTestUser(t, 1, "ADMIN", "Builtin Admin", "admin", "admin-password")
	insertUserAuthTestUser(t, 2, "SUBADMIN", "admin", "admin", "sub-password")
	insertUserAuthTestUser(t, 3, "MASTER", "Master User", "master", "master-password")
	insertUserAuthTestUser(t, 4, "USER1", "Normal User", "ham", "user-password")

	builtinToken := issueMasterRoleTestToken(t, "ADMIN")
	subAdminToken := issueMasterRoleTestToken(t, "SUBADMIN")

	// 1. 逗号注入提权：roles: ["admin,master"] 在 create 与 update 均须被拒绝
	reqCreate := httptest.NewRequest(http.MethodPost, "/user/create", strings.NewReader(
		`{"callsign":"INJ1","name":"Inj","password":"secret","roles":["admin,master"]}`,
	))
	reqCreate.Header.Set("x-token", builtinToken)
	respCreate := httptest.NewRecorder()
	(&jsonapi{}).httpAddUser(respCreate, reqCreate)
	requireMasterRoleProtectionResponse(t, respCreate)

	reqUpdate := httptest.NewRequest(http.MethodPost, "/user/update", strings.NewReader(
		`{"id":4,"callsign":"USER1","roles":["ham,master"],"status":1}`,
	))
	reqUpdate.Header.Set("x-token", builtinToken)
	respUpdate := httptest.NewRecorder()
	(&jsonapi{}).httpUpdateUser(respUpdate, reqUpdate)
	requireMasterRoleProtectionResponse(t, respUpdate)

	// 2. 普通 admin 即使把 Name 设为 "admin"，也不能冒充内置 admin 修改内置 admin 或 master
	if isBuiltinAdmin(&userinfo{CallSign: "SUBADMIN", Name: "admin", Roles: []string{"admin"}}) {
		t.Fatal("ordinary admin with Name='admin' was treated as builtin admin")
	}

	reqModMaster := httptest.NewRequest(http.MethodPost, "/user/update", strings.NewReader(
		`{"id":3,"callsign":"MASTER","roles":["master"],"status":1,"password":"hacked"}`,
	))
	reqModMaster.Header.Set("x-token", subAdminToken)
	respModMaster := httptest.NewRecorder()
	(&jsonapi{}).httpUpdateUser(respModMaster, reqModMaster)
	if !strings.Contains(respModMaster.Body.String(), "无权修改 master 账号") {
		t.Fatalf("sub-admin modified master: %s", respModMaster.Body.String())
	}

	// 3. 普通 admin 不得删除 master
	reqDelMaster := httptest.NewRequest(http.MethodPost, "/user/delete", strings.NewReader(`{"id":3}`))
	reqDelMaster.Header.Set("x-token", subAdminToken)
	respDelMaster := httptest.NewRecorder()
	(&jsonapi{}).httpDeleteUser(respDelMaster, reqDelMaster)
	if !strings.Contains(respDelMaster.Body.String(), "内置账号无法删除") {
		t.Fatalf("sub-admin deleted master: %s", respDelMaster.Body.String())
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM users WHERE id=3`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("master user missing after blocked delete: count=%d err=%v", count, err)
	}
}

func TestRelayUpdateIDORBlocked(t *testing.T) {
	setupUserAuthTestDB(t)
	_, err := db.Exec(`
		CREATE TABLE relay (
			id INTEGER PRIMARY KEY,
			name TEXT,
			up_freq TEXT,
			down_freq TEXT,
			send_ctss TEXT,
			recive_ctss TEXT,
			ower_callsign TEXT,
			status INTEGER,
			note TEXT,
			create_time TEXT,
			update_time TEXT
		);
		INSERT INTO relay (id, name, up_freq, down_freq, send_ctss, recive_ctss, ower_callsign, status, note, create_time, update_time)
		VALUES (10, 'OriginalRelay', '439.100', '434.100', '88.5', '88.5', 'VICTIM', 1, '', '', '');
	`)
	if err != nil {
		t.Fatal(err)
	}
	insertUserAuthTestUser(t, 2, "ATTACKER", "Attacker", "ham", "pw")

	oldTokenKey := TokenKey
	TokenKey = []byte("relay-idor-test-signing-key-32bytes")
	t.Cleanup(func() { TokenKey = oldTokenKey })
	tok, err := GenerateToken("ATTACKER", []string{"ham"})
	if err != nil {
		t.Fatal(err)
	}

	// 攻击者在请求体中伪造 ower_callsign=ATTACKER，试图篡改 id=10 (属于 VICTIM)
	req := httptest.NewRequest(http.MethodPost, "/relay/update", strings.NewReader(
		`{"id":10,"name":"Hacked","ower_callsign":"ATTACKER","status":1}`,
	))
	req.Header.Set("x-token", tok)
	rec := httptest.NewRecorder()
	(&jsonapi{}).httpUpdaterelay(rec, req)

	if !strings.Contains(rec.Body.String(), "没有权限") {
		t.Fatalf("expected permission denied, got: %s", rec.Body.String())
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM relay WHERE id=10`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "OriginalRelay" {
		t.Fatalf("relay was modified by non-owner: name=%q", name)
	}
}

func TestOperatorLogBlocksOIDCVirtualUser(t *testing.T) {
	setupUserAuthTestDB(t)
	_, err := db.Exec(`INSERT INTO operator_log (timestamp, content, event_type, operator, operator_id) VALUES ('2026-01-01 00:00:00', 'ADMIN 1.2.3.4', '登录成功', '', 0)`)
	if err != nil {
		t.Fatal(err)
	}

	oldConf := conf.OIDC
	conf.OIDC.Enabled = true
	conf.OIDC.Issuer = "https://idp.example.com"
	conf.OIDC.ClientID = "nrl"
	conf.OIDC.RedirectURL = "https://nrl.example.com/callback"
	conf.OIDC.VirtualLogin = true
	t.Cleanup(func() { conf.OIDC = oldConf })

	oldTokenKey := TokenKey
	TokenKey = []byte("oplog-virtual-test-signing-key-32bytes")
	t.Cleanup(func() { TokenKey = oldTokenKey })

	tok, err := GenerateOIDCToken("VIRTUAL1", "Virtual", []string{"ham"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { userlist.Delete("VIRTUAL1") })

	req := httptest.NewRequest(http.MethodPost, "/operatorlog/list", strings.NewReader(`{}`))
	req.Header.Set("x-token", tok)
	rec := httptest.NewRecorder()
	(&jsonapi{}).httpOperatorLogList(rec, req)

	if strings.Contains(rec.Body.String(), "ADMIN 1.2.3.4") {
		t.Fatalf("OIDC virtual user leaked operator_id=0 logs: %s", rec.Body.String())
	}
}

func TestNormalUserCannotOraclePhoneViaUserListFilter(t *testing.T) {
	setupUserAuthTestDB(t)
	insertUserAuthTestUser(t, 1, "USER1", "Normal User", "ham", "pw")
	insertUserAuthTestUser(t, 2, "TARGET", "Target User", "ham", "pw")
	if _, err := db.Exec(`UPDATE users SET phone='13898765432' WHERE id=2`); err != nil {
		t.Fatal(err)
	}

	oldTokenKey := TokenKey
	TokenKey = []byte("phone-oracle-test-signing-key-32bytes")
	t.Cleanup(func() { TokenKey = oldTokenKey })
	tok, err := GenerateToken("USER1", []string{"ham"})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/user/list", strings.NewReader(`{"namephone":"9876"}`))
	req.Header.Set("x-token", tok)
	rec := httptest.NewRecorder()
	(&jsonapi{}).httpUserList(rec, req)

	var decoded struct {
		Data struct {
			Total int `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v, body=%s", err, rec.Body.String())
	}
	if decoded.Data.Total != 0 {
		t.Fatalf("normal user probed hidden phone digits via namephone filter: total=%d", decoded.Data.Total)
	}
}

func TestClientIPIgnoresSpoofedLeftmostXFF(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/user/login", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Forwarded-For", "127.0.0.1, 203.0.113.9")

	if got := clientIP(req); got != "203.0.113.9" {
		t.Fatalf("clientIP = %q, want 203.0.113.9 (must not trust spoofed leftmost 127.0.0.1)", got)
	}

	// 非回环直连不可伪造 XFF/X-Real-IP
	direct := httptest.NewRequest(http.MethodPost, "/user/login", nil)
	direct.RemoteAddr = "198.51.100.5:40000"
	direct.Header.Set("X-Real-IP", "127.0.0.1")
	direct.Header.Set("X-Forwarded-For", "127.0.0.1")
	if got := clientIP(direct); got != "198.51.100.5" {
		t.Fatalf("direct clientIP = %q, want 198.51.100.5", got)
	}
}

func TestBillingMarkOrderPaidConcurrentIdempotent(t *testing.T) {
	setupUserAuthTestDB(t)
	_, err := db.Exec(`
		CREATE TABLE billing_orders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			out_trade_no TEXT UNIQUE,
			user_id INTEGER,
			callsign TEXT,
			package_id INTEGER,
			months INTEGER,
			amount_cents INTEGER,
			status TEXT,
			prepay_id TEXT,
			code_url TEXT,
			transaction_id TEXT,
			payer_openid TEXT,
			paid_at TEXT,
			expire_before TEXT,
			expire_after TEXT,
			raw_notify TEXT,
			create_time TEXT,
			update_time TEXT
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	insertUserAuthTestUser(t, 1, "BG1PAY", "Pay User", "ham", "pw")
	baseExpire := time.Now().AddDate(0, 1, 0).Format("2006-01-02 15:04:05")
	if _, err := db.Exec(`UPDATE users SET expire_time=? WHERE id=1`, baseExpire); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO billing_orders (out_trade_no,user_id,callsign,package_id,months,amount_cents,status,create_time,update_time) VALUES ('ORDER1',1,'BG1PAY',1,3,3000,'NOTPAY','','')`); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := markBillingOrderPaid("ORDER1", "TX123", "OPENID1", "2026-12-18 10:00:00", "{}"); err != nil {
				t.Errorf("markBillingOrderPaid failed: %v", err)
			}
		}()
	}
	wg.Wait()

	var finalExpire string
	if err := db.QueryRow(`SELECT expire_time FROM users WHERE id=1`).Scan(&finalExpire); err != nil {
		t.Fatal(err)
	}
	baseT, _ := parseAccountExpireTime(baseExpire)
	wantExpire := baseT.AddDate(0, 3, 0).Format("2006-01-02 15:04:05")
	if finalExpire != wantExpire {
		t.Fatalf("expire_time = %q, want %q (double/multiple extension occurred!)", finalExpire, wantExpire)
	}
}

func TestVoiceArbitrationDoesNotPolluteRoomStateOnRejectedPreempt(t *testing.T) {
	serverConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer serverConn.Close()

	addrA := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 45001}
	addrB := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 45002}
	addrC := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 45003}

	devA := &deviceInfo{ID: 1, CallSign: "BG1AAA", SSID: 1, DevModel: 101, Priority: 100}
	devA.setUDPAddr(addrA)
	devB := &deviceInfo{ID: 2, CallSign: "BG2BBB", SSID: 2, DevModel: 101, Priority: 100}
	devB.setUDPAddr(addrB)
	devC := &deviceInfo{ID: 3, CallSign: "BG3CCC", SSID: 3, DevModel: 101, Priority: 100}
	devC.setUDPAddr(addrC)

	gp := &group{
		ID:       1999,
		Name:     "arb-room",
		Type:     0,
		connPool: &currentConnPool{devConnMap: make(map[string]*deviceInfo)},
	}
	gp.connPool.ensureDevice(addrA.String(), devA)
	gp.connPool.ensureDevice(addrB.String(), devB)
	gp.connPool.ensureDevice(addrC.String(), devC)

	rawA := encodeNRL21("BG1AAA", 1, 1, 101, 0, bytes.Repeat([]byte{0xd5}, 160))
	nrlA, err := newNRL21packet(addrA, rawA)
	if err != nil {
		t.Fatal(err)
	}
	rawB := encodeNRL21("BG2BBB", 2, 1, 101, 0, bytes.Repeat([]byte{0xd5}, 160))
	nrlB, err := newNRL21packet(addrB, rawB)
	if err != nil {
		t.Fatal(err)
	}
	nrlB.timeStamp = nrlA.timeStamp.Add(50 * time.Millisecond)

	forwardVoiceWithMetrics(nrlA, devA, rawA, serverConn, gp, 63)
	forwardVoiceWithMetrics(nrlB, devB, rawB, serverConn, gp, 63)

	// B 抢话被拒后，B 的 VoiceTime 必须仍为 0，且 WS 房间状态发言人仍为 BG1AAA
	devB.stateMu.RLock()
	bVoiceTime := devB.VoiceTime
	devB.stateMu.RUnlock()
	if bVoiceTime != 0 {
		t.Fatalf("rejected speaker VoiceTime = %d, want 0", bVoiceTime)
	}

	roomKey := roomKeyFromGroup(gp)
	callWSHub.mu.RLock()
	entry := callWSHub.roomStates[roomKey]
	callWSHub.mu.RUnlock()
	t.Cleanup(func() { callWSHub.onPublicGroupRemoved(gp.ID) })

	if entry == nil || entry.Callsign != "BG1AAA" {
		t.Fatalf("room active speaker polluted by rejected preempt: %+v", entry)
	}
}

func TestGroupIsolationAndSafeMixPCMLifecycle(t *testing.T) {
	gp0 := &group{ID: 0, Name: "Lobby", connPool: &currentConnPool{devConnMap: make(map[string]*deviceInfo)}, devMap: make(map[int]*deviceInfo)}
	gp999 := &group{ID: 999, Name: "FullNet", connPool: &currentConnPool{devConnMap: make(map[string]*deviceInfo)}, devMap: make(map[int]*deviceInfo)}
	setPublicGroup(0, gp0)
	setPublicGroup(999, gp999)
	t.Cleanup(func() {
		deletePublicGroupEntry(0)
		deletePublicGroupEntry(999)
	})

	dev200 := &deviceInfo{ID: 10, CallSign: "SRV200", SSID: 200, CallSignSSID: "SRV200-200", DevModel: 200, GroupID: 0}
	if _, err := changeDevGroup(dev200, 999); err == nil {
		t.Fatal("200 device was allowed to join group 999")
	}

	dev255 := &deviceInfo{ID: 11, CallSign: "NET255", SSID: 255, CallSignSSID: "NET255-255", DevModel: 255, GroupID: 999}
	if _, err := changeDevGroup(dev255, 0); err == nil {
		t.Fatal("255 device was allowed to leave group 999")
	}

	// 原房间已不存在的孤儿设备仍应允许迁回 0 号大厅
	orphan := &deviceInfo{ID: 12, CallSign: "BG1ORP", SSID: 1, CallSignSSID: "BG1ORP-1", DevModel: 101, GroupID: 8888}
	if _, err := changeDevGroup(orphan, 0); err != nil {
		t.Fatalf("orphan device could not change group to 0: %v", err)
	}

	// 内置房间 < 1000 禁止删除
	if err := deletePublicGroup(&group{ID: 0}); err == nil {
		t.Fatal("built-in group 0 was allowed to be deleted")
	}
	if err := deletePublicGroup(&group{ID: 999}); err == nil {
		t.Fatal("built-in group 999 was allowed to be deleted")
	}

	// 并发 startMixPCM / stopMixPCM / MarshalJSON 无 double-close panic 与 data race
	gpMix := &group{
		ID:       2001,
		Name:     "Conf",
		Type:     7,
		connPool: &currentConnPool{devConnMap: make(map[string]*deviceInfo)},
		devMap:   make(map[int]*deviceInfo),
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				if id%3 == 0 {
					gpMix.startMixPCM()
				} else if id%3 == 1 {
					gpMix.stopMixPCM()
				} else {
					gpMix.setDevCounts(j, j+1)
					_, _ = jsonextra.Marshal(gpMix)
				}
			}
		}(i)
	}
	wg.Wait()
	gpMix.stopMixPCM()
}

func TestWSCallClientSlowConsumerDoesNotBlock(t *testing.T) {
	hub := newWSCallHub()
	client := newWSCallClient(hub, nil, nil, "198.51.100.1")
	if !hub.tryAddClient(client) {
		t.Fatal("failed to add first ws client")
	}

	// 填满发送队列后，后续发送必须立刻返回 errWSClientSlow 而绝不阻塞
	for i := 0; i < wsCallSendQueueSize; i++ {
		if err := client.sendJSON(wsCallMessage{Type: "pong"}); err != nil {
			t.Fatalf("enqueue %d failed unexpectedly: %v", i, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- client.sendJSON(wsCallMessage{Type: "pong"})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errWSClientSlow) {
			t.Fatalf("expected errWSClientSlow, got %v", err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("sendJSON blocked on full slow-client queue")
	}
}

func TestUpdateUserPreservesPrivateRoomConnPool(t *testing.T) {
	setupUserAuthTestDB(t)
	insertUserAuthTestUser(t, 1, "BG1PRV", "Private User", "ham", "pw")

	cached := &userinfo{ID: 1, CallSign: "BG1PRV", Name: "Private User", Status: 1, Roles: []string{"ham"}}
	cached.userinit()
	dev := &deviceInfo{ID: 99, CallSign: "BG1PRV", SSID: 1, GroupID: 1}
	cached.Groups[1].connPool.ensureDevice("192.0.2.1:9999", dev)
	userlist.Store("BG1PRV", cached)
	t.Cleanup(func() { userlist.Delete("BG1PRV") })

	if err := updateUserProfile(1, "4600001", "AB12", "https://example.com/a.png", ""); err != nil {
		t.Fatalf("updateUserProfile failed: %v", err)
	}
	afterRaw, ok := userlist.Load("BG1PRV")
	if !ok {
		t.Fatal("user disappeared from userlist")
	}
	after := afterRaw.(*userinfo)
	if after.Groups[1].connPool.count() != 1 {
		t.Fatalf("private room connPool wiped by updateUserProfile: count=%d", after.Groups[1].connPool.count())
	}
	if after.MDCID != "AB12" || after.DMRID != "4600001" {
		t.Fatalf("cached user profile fields not updated: mdcid=%q dmrid=%q", after.MDCID, after.DMRID)
	}
}

func TestDeviceEEPROMBoundsSafety(t *testing.T) {
	dev := &deviceInfo{ID: 55, CallSign: "BG1EEP", SSID: 1, CallSignSSID: "BG1EEP-1"}
	setDevByCallsignSSID("BG1EEP-1", dev)
	t.Cleanup(func() { deleteDevByCallsignSSID("BG1EEP-1") })

	// DeviceParm == nil 时不可 panic，应返回明确错误
	if _, err := changeDeviceByteParm("BG1EEP-1", 0, "1"); err == nil {
		t.Fatal("expected error when DeviceParm is nil")
	}
	if _, err := changeDeviceCallsignSSIDParm("BG1EEP-1", "INVALID_NO_DASH"); err == nil {
		t.Fatal("expected error for malformed newcallsignssid")
	}
	if _, err := changeDevice2W(&control{CallSign: "BG1EEP", SSID: 1}); err == nil {
		t.Fatal("expected error when DeviceParm is nil in changeDevice2W")
	}
}
