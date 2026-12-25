package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	//"github.com/lib/pq"
)

// dummyBcryptHash 用于用户不存在时的常量时间比对，避免通过登录响应延迟枚举账号。
var (
	dummyBcryptHash, _ = bcrypt.GenerateFromPassword([]byte("nrllink-dummy-timing-guard"), bcrypt.DefaultCost)
	userCacheMu        sync.RWMutex
)

type userinfo struct {
	//uUID     string `db:"uuid"`
	PID         string `db:"pid" json:"pid"`
	ID          int    `db:"id" json:"id"`
	OIDCVirtual bool   `json:"oidc_virtual,omitempty"` //true 表示无本地账号的 OIDC 临时会话
	Name        string `db:"name" json:"name"`
	CallSign    string `db:"callsign" json:"callsign"`
	MDCID       string `db:"mdcid" json:"mdcid"`
	DMRID       string `db:"dmrid" json:"dmrid"`
	Gird        string `db:"gird" json:"gird"`
	Phone       string `db:"phone" json:"phone"`
	Password    string `db:"password" json:"password"`
	//	JobTime  string `db:"job_time" json:"job_time"`
	Birthday string `db:"birthday" json:"birthday"`
	Sex      int    `db:"sex" json:"sex"`
	Address  string
	Mail     string
	//CanSpeekerDev *connPoll
	//GroupsList []map[uint64]bool
	DevList map[int]*deviceInfo `json:"devlist"` //key 房间号
	//ConnPoll map[int]*currentConnPool //群组连接池表，每个组有一个连接池列表 /key为组号
	Groups map[int]*group //呼号map
	//	userID        int            `db:"user_id" json:"user_id"`
	//Position          int                 `db:"position" json:"position"`
	Introduction string   `db:"introduction" json:"introduction"`
	Avatar       string   `db:"avatar" json:"avatar"`
	Roles        []string `db:"roles" json:"roles"`
	UpdateTime   string   `db:"update_time" json:"update_time"`
	CreateTime   string   `db:"create_time" json:"create_time"`
	OIDCSub      string   `json:"oidc_sub,omitempty"`

	Routes        string        `json:"routes" db:"routes"`
	Status        int           `json:"status" db:"status"`
	LastLoginTime string        `json:"last_login_time" db:"last_login_time"`
	LastLoginIP   string        `json:"last_login_ip" db:"last_login_ip"`
	ExpireTime    string        `json:"expire_time" db:"expire_time"`
	LoginErrTimes int           `json:"login_err_times" db:"login_err_times"`
	AlarmMsg      bool          `json:"alarm_msg" db:"alarm_msg"`
	NickName      string        `json:"nickname" db:"nickname"`
	OpenID        string        `json:"openid" db:"openid"`
	TalkDuration  time.Duration `json:"talk_duration"`
	TalkTimes     int           `json:"talk_times"`
}

type role struct {
	ID          int    `json:"id" db:"id"`
	NameKey     string `json:"key" db:"name_key"`
	Name        string `json:"name" db:"name"`
	Description string `json:"description" db:"description"`
	Routes      string `json:"routes" db:"routes"`
}

// func getRoutes() []role {
// 	r := []role{}

// 	err := db.Select(&r, "SELECT * FROM routes ")

// 	if err != nil {
// 		log.Println("查询菜单路由表错误: ", err)
// 		return nil

// 	}
// 	//fmt.Println(emp)
// 	return r

// }

func (s *userinfo) getExpireTime() string {
	if s == nil {
		return ""
	}
	userCacheMu.RLock()
	defer userCacheMu.RUnlock()
	return s.ExpireTime
}

func (s *userinfo) setExpireTime(expireTime string) {
	if s == nil {
		return
	}
	userCacheMu.Lock()
	s.ExpireTime = expireTime
	userCacheMu.Unlock()
}

func (s *userinfo) setAvatar(avatar string) {
	if s == nil {
		return
	}
	userCacheMu.Lock()
	s.Avatar = avatar
	userCacheMu.Unlock()
}

func (s *userinfo) setRadioIDs(dmrid, mdcid string) {
	if s == nil {
		return
	}
	userCacheMu.Lock()
	s.DMRID = dmrid
	s.MDCID = mdcid
	userCacheMu.Unlock()
}

// normalizeRoles 拆分可能包含逗号的角色项并去空白、去重，
// 防止通过 ["admin,master"] 等逗号拼接绕过角色权限检查。
func normalizeRoles(roles []string) []string {
	seen := make(map[string]struct{}, len(roles))
	out := make([]string, 0, len(roles))
	for _, item := range roles {
		for _, part := range strings.Split(item, ",") {
			r := strings.TrimSpace(part)
			if r == "" {
				continue
			}
			if _, ok := seen[r]; ok {
				continue
			}
			seen[r] = struct{}{}
			out = append(out, r)
		}
	}
	return out
}

func getRoles(includeAdmin bool) []*role {
	rl := []*role{}

	q := "SELECT id, name_key, name, description, routes FROM roles"
	if !includeAdmin {
		q += " WHERE name_key != 'admin'"
	}

	rows, err := db.Query(q)

	if err != nil {
		log.Println("查询角色列表错误: ", err)
		return nil

	}
	defer rows.Close()

	for rows.Next() {
		r := &role{}

		err = rows.Scan(&r.ID, &r.NameKey, &r.Name, &r.Description, &r.Routes)

		if err != nil {
			log.Println("select roles err :", err)
			continue
		}

		rl = append(rl, r)

	}
	if err := rows.Err(); err != nil {
		log.Println("遍历角色列表错误: ", err)
		return nil
	}
	//fmt.Println(emp)
	return rl

}

func (s *role) String() string {

	return fmt.Sprintf("NameKey:%v Name:%v", s.NameKey, s.Name)

}

func (s *userinfo) String() string {

	return fmt.Sprintf("Name:%v Phone:%v ", s.Name, s.Phone)

}

// maskPhone 手机号脱敏：保留前3位和后4位，中间以 * 代替
func maskPhone(phone string) string {
	n := len(phone)
	switch {
	case n >= 11:
		return phone[:3] + strings.Repeat("*", n-7) + phone[n-4:]
	case n >= 7:
		return phone[:2] + strings.Repeat("*", n-4) + phone[n-2:]
	default:
		return phone
	}
}

// maskPID 身份证号脱敏：保留前4位和后4位，中间以 * 代替
func maskPID(pid string) string {
	n := len(pid)
	switch {
	case n >= 10:
		return pid[:4] + strings.Repeat("*", n-8) + pid[n-4:]
	case n > 4:
		return pid[:1] + strings.Repeat("*", n-1)
	default:
		return pid
	}
}

// desensitizePID 对身份证号做脱敏处理
func (s *userinfo) desensitizePID() {
	s.PID = maskPID(s.PID)
}

// desensitize 对返回前端的敏感字段（手机号、身份证号）做脱敏处理
func (s *userinfo) desensitize() {
	s.Phone = maskPhone(s.Phone)
	s.PID = maskPID(s.PID)
}

// desensitizeUserList 按查看者角色处理用户列表：master 可查看完整手机号，身份证号仍脱敏。
func desensitizeUserList(users []userinfo, viewer *userinfo) {
	viewFullPhone := checkrole(viewer, []string{"master"})
	for i := range users {
		if viewFullPhone {
			users[i].desensitizePID()
		} else {
			users[i].desensitize()
		}
	}
}

// isBuiltinAdmin 判断是否为内置 admin 账号（拥有 admin 角色且呼号为 ADMIN），
// 仅按不可轻易冒充的 CallSign 判定，禁止仅通过修改 Name 为 "admin" 冒充内置管理员。
func isBuiltinAdmin(u *userinfo) bool {
	return u != nil && checkrole(u, []string{"admin"}) &&
		strings.EqualFold(strings.TrimSpace(u.CallSign), "admin")
}

func getRoleByKey(key string) *role {

	r := &role{}

	row := db.QueryRow("SELECT id, name_key, name, description, routes from roles where name_key=?", key)
	err := row.Scan(&r.ID, &r.NameKey, &r.Name, &r.Description, &r.Routes)
	if err != nil {
		log.Println("query role by key err:", err, r, key)
	}
	return r
}

func addRole(r *role) {

	//	fmt.Println("routes:", r)

	_, err := db.Exec("insert into  roles (name_key,name,description,routes) VALUES (?,?,?,?)", r.NameKey, r.Name, r.Description, r.Routes)
	if err != nil {
		log.Println("add role failed, ", err)
		return
	}

}

func updateRole(r *role) {

	_, err := db.Exec("update roles set name_key=?,name=?,description=?,routes=? where id=?", r.NameKey, r.Name, r.Description, r.Routes, r.ID)
	if err != nil {
		log.Println("exec update role failed, ", err)
		return
	}

}

func delRole(k string) {

	if k == "admin" {
		return
	}
	_, err := db.Exec("delete from  roles  where name_key=?", k)
	if err != nil {
		log.Println("exec del role failed, ", err)
		return
	}

}

func selectuser(w string, args []any, p string, sort string) ([]userinfo, int) {

	emp := []userinfo{}

	query := fmt.Sprintf(`SELECT id,pid,name,phone,
	 callsign,gird,birthday,mdcid,dmrid,
	 sex,nickname,openid,avatar,address, status,
	 last_login_time, login_err_times, last_login_ip,
	 alarm_msg,roles,create_time,update_time,expire_time FROM users  %v  %v  %v  `, w, sort, p)

	//fmt.Println(query)

	rows, err := db.Query(query, args...)
	if err != nil {
		log.Println("查询用户列表错误: ", err, "\n", query)
		return nil, 0
	}
	defer rows.Close()

	for rows.Next() {

		r := userinfo{}
		var roles string
		err := rows.Scan(&r.ID, &r.PID, &r.Name, &r.Phone,
			&r.CallSign, &r.Gird, &r.Birthday, &r.MDCID, &r.DMRID,
			&r.Sex, &r.NickName, &r.OpenID, &r.Avatar, &r.Address, &r.Status,
			&r.LastLoginTime, &r.LoginErrTimes, &r.LastLoginIP,
			&r.AlarmMsg, &roles, &r.CreateTime, &r.UpdateTime, &r.ExpireTime,
		)
		if err != nil {
			log.Println("getuser by username err :", err, "\n", query)
			continue
		}
		r.Roles = strings.Split(roles, ",")
		emp = append(emp, r)
	}

	if err := rows.Err(); err != nil {
		log.Println("查询用户列表错误: ", err, "\n", query)
		return nil, 0

	}

	var t int
	q := fmt.Sprintf(`SELECT count(*) as total FROM users  %v  `, w)
	//fmt.Println(q)
	row := db.QueryRow(q, args...)
	err = row.Scan(&t)
	if err != nil {
		log.Println(" 查询用户列表total错误 err:", err, t)
		return nil, 0
	}
	//fmt.Println(emp)
	return emp, t
	//fmt.Println(emp)

}

func getuser(username string) (*userinfo, error) {

	r := &userinfo{}

	var roles string

	username = strings.ToUpper(username)

	query := `SELECT id,pid,name,phone,
	callsign,gird,birthday,mdcid,dmrid,
	sex,nickname,openid,avatar,address, status,
	last_login_time, login_err_times, last_login_ip,
	alarm_msg,roles,create_time,update_time,expire_time FROM users where phone=? or callsign=? `

	row := db.QueryRow(query, username, username)
	err := row.Scan(&r.ID, &r.PID, &r.Name, &r.Phone,
		&r.CallSign, &r.Gird, &r.Birthday, &r.MDCID, &r.DMRID,
		&r.Sex, &r.NickName, &r.OpenID, &r.Avatar, &r.Address, &r.Status,
		&r.LastLoginTime, &r.LoginErrTimes, &r.LastLoginIP,
		&r.AlarmMsg, &roles, &r.CreateTime, &r.UpdateTime, &r.ExpireTime)
	if err != nil {
		// ErrNoRows 是正常情况（用户不存在或 OIDC 虚拟账号回退），不记录日志
		if !errors.Is(err, sql.ErrNoRows) {
			log.Println("getuser by username err :", err, "\n", query)
		}
		return nil, err
	}

	r.Roles = strings.Split(roles, ",")

	// r.userinit()
	// userlist.Store(r.CallSign, *r)

	return r, nil
}

// getuserByOIDCSub 按 OIDC sub 查询用户（OIDC 登录账号绑定）
func getuserByOIDCSub(sub string) (*userinfo, error) {

	r := &userinfo{}

	var roles string

	query := `SELECT id,pid,name,phone,
	callsign,gird,birthday,mdcid,dmrid,
	sex,nickname,openid,avatar,address, status,
	last_login_time, login_err_times, last_login_ip,
	alarm_msg,roles,create_time,update_time,expire_time FROM users where oidc_sub=? `

	row := db.QueryRow(query, sub)
	err := row.Scan(&r.ID, &r.PID, &r.Name, &r.Phone,
		&r.CallSign, &r.Gird, &r.Birthday, &r.MDCID, &r.DMRID,
		&r.Sex, &r.NickName, &r.OpenID, &r.Avatar, &r.Address, &r.Status,
		&r.LastLoginTime, &r.LoginErrTimes, &r.LastLoginIP,
		&r.AlarmMsg, &roles, &r.CreateTime, &r.UpdateTime, &r.ExpireTime)
	if err != nil {
		return nil, err
	}

	r.Roles = strings.Split(roles, ",")
	r.OIDCSub = sub

	return r, nil
}

// getuserByCallsign 仅按呼号查询用户（OIDC 登录匹配本地账号用，避免呼号串误匹配手机号）
func getuserByCallsign(callsign string) (*userinfo, error) {

	r := &userinfo{}

	var roles string

	callsign = strings.ToUpper(callsign)

	query := `SELECT id,pid,name,phone,
	callsign,gird,birthday,mdcid,dmrid,
	sex,nickname,openid,avatar,address, status,
	last_login_time, login_err_times, last_login_ip,
	alarm_msg,roles,create_time,update_time,expire_time FROM users where callsign=? `

	row := db.QueryRow(query, callsign)
	err := row.Scan(&r.ID, &r.PID, &r.Name, &r.Phone,
		&r.CallSign, &r.Gird, &r.Birthday, &r.MDCID, &r.DMRID,
		&r.Sex, &r.NickName, &r.OpenID, &r.Avatar, &r.Address, &r.Status,
		&r.LastLoginTime, &r.LoginErrTimes, &r.LastLoginIP,
		&r.AlarmMsg, &roles, &r.CreateTime, &r.UpdateTime, &r.ExpireTime)
	if err != nil {
		return nil, err
	}

	r.Roles = strings.Split(roles, ",")

	return r, nil
}

func getuserByID(id int) (*userinfo, error) {
	r := &userinfo{}
	var roles string

	query := `SELECT id,pid,name,phone,
	callsign,gird,birthday,mdcid,dmrid,
	sex,nickname,openid,avatar,address, status,
	last_login_time, login_err_times, last_login_ip,
	alarm_msg,roles,create_time,update_time,expire_time FROM users where id=? `

	row := db.QueryRow(query, id)
	err := row.Scan(&r.ID, &r.PID, &r.Name, &r.Phone,
		&r.CallSign, &r.Gird, &r.Birthday, &r.MDCID, &r.DMRID,
		&r.Sex, &r.NickName, &r.OpenID, &r.Avatar, &r.Address, &r.Status,
		&r.LastLoginTime, &r.LoginErrTimes, &r.LastLoginIP,
		&r.AlarmMsg, &roles, &r.CreateTime, &r.UpdateTime, &r.ExpireTime)
	if err != nil {
		log.Println("getuser by id err :", err, "\n", query)
		return nil, err
	}

	r.Roles = strings.Split(roles, ",")
	return r, nil
}

func getEmpListByRole(role string) ([]userinfo, int) {

	emp := []userinfo{}

	rolePattern := "%," + escapeLikePattern(strings.TrimSpace(role)) + ",%"

	query := `SELECT id,name,callsign,gird,phone,birthday,mdcid,dmrid,
	sex,avatar,address,roles,introduction,alarm_msg,status,update_time,last_login_time,
	login_err_times,create_time,openid,nickname,pid,last_login_ip,expire_time FROM users
	 where (',' || roles || ',') like ? ESCAPE '\' ORDER BY id ASC`

	rows, err := db.Query(query, rolePattern)

	if err != nil {
		log.Println("按角色查询用户列表错误: ", err, '\n', query)
		return nil, 0

	}
	defer rows.Close()

	for rows.Next() {

		r := userinfo{}
		var roles string
		err := rows.Scan(&r.ID, &r.Name, &r.CallSign, &r.Gird, &r.Phone, &r.Birthday, &r.MDCID, &r.DMRID,
			&r.Sex, &r.Avatar, &r.Address,
			&roles, &r.Introduction, &r.AlarmMsg, &r.Status, &r.UpdateTime, &r.LastLoginTime, &r.LoginErrTimes,
			&r.CreateTime, &r.OpenID, &r.NickName, &r.PID, &r.LastLoginIP, &r.ExpireTime)
		if err != nil {
			log.Println("getuser by username err :", err, "\n", query)
			continue
		}
		r.Roles = normalizeRoles([]string{roles})
		emp = append(emp, r)
	}
	if err := rows.Err(); err != nil {
		log.Println("遍历角色用户列表错误: ", err, "\n", query)
		return nil, 0
	}

	var t int
	q := `SELECT count(*) as total FROM users where (',' || roles || ',') like ? ESCAPE '\'`
	//fmt.Println(q)
	row := db.QueryRow(q, rolePattern)
	err = row.Scan(&t)

	if err != nil {
		log.Println(" 查询教师用户列表total错误 err:", err, '\n', q, t)
		return nil, 0
	}
	//fmt.Println(emp)
	return emp, t
	//fmt.Println(emp)

}

func checkrole(emp *userinfo, roles []string) bool {
	if emp == nil {
		return false
	}
	for _, rv := range roles {
		for _, item := range emp.Roles {
			for _, part := range strings.Split(item, ",") {
				if strings.TrimSpace(part) == rv {
					return true
				}
			}
		}
	}

	return false
}

func loginCheck(password string, username string, ip string) ([]string, bool) {

	//pass, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)

	//fmt.Println("user login:", username, password, string(pass), err)

	username = strings.ToUpper(username)

	type resault struct {
		Password      string   `db:"password"`
		Roles         []string `db:"roles"`
		Status        int      `db:"status"`
		LoginErrTimes int      `db:"login_err_times"`
	}
	r := &resault{}

	var roles string

	row := db.QueryRow("SELECT password ,login_err_times,status,roles FROM users where phone=? or callsign=?", username, username)
	err := row.Scan(&r.Password, &r.LoginErrTimes, &r.Status, &roles)
	if err != nil {
		// 无论账号是否存在均执行一次 bcrypt 比较，避免通过响应时延枚举有效账号
		if len(dummyBcryptHash) > 0 {
			_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		}
		// 不记录用户输入的密码，避免明文凭据落盘到日志
		log.Println("login err:", err, username)
		return nil, false
	}

	r.Roles = normalizeRoles([]string{roles})

	var passwordOK bool

	err = bcrypt.CompareHashAndPassword([]byte(r.Password), []byte(password))
	if err == nil {
		passwordOK = true
	}

	if passwordOK {
		_, err = db.Exec(`update users set last_login_time=CURRENT_TIMESTAMP,last_login_ip=?,login_err_times=0 where phone=? or callsign=?`, ip, username, username)
		if err != nil {
			log.Println("update users last_login_time and last_login_ip  failed, ", err)
			return nil, false
		}

	}

	if !passwordOK {
		_, err = db.Exec(`update users set login_err_times = login_err_times + 1 where phone=? or callsign=?`, username, username)
		if err != nil {
			log.Println("update user login_err_times failed ,and password err ", err)
			return nil, false
		}

	}

	//fmt.Println(r.PasswordOK, r.Status, r.LoginErrTimes)

	return r.Roles, passwordOK && r.Status == 1

}

// func roleCheck() {
// 	db.Exec(`select  '{"admin"}' <@ role from user`)
// }

// func updateop() {
// 	res, err := db.Exec("update user set username=? where user_id=?", "stu0003", 1)
// 	if err != nil {
// 		fmt.Println("exec failed, ", err)
// 		return
// 	}
// 	row, err := res.RowsAffected()
// 	if err != nil {
// 		fmt.Println("rows failed, ", err)
// 	}
// 	fmt.Println("update succ:", row)
// }

// func updatePassword() {
// 	db.Exec("UPDATE user  SET password = crypt('123', gen_salt('md5'))")
// 	db.Exec("SELECT password = crypt('123', password) FROM user where mobile_phone=")
// }

func addUser(e *userinfo) error {

	password, err := bcrypt.GenerateFromPassword([]byte(e.Password), bcrypt.DefaultCost)

	if err != nil {
		return err
	}

	// 插入数据

	//	fmt.Println("user:", e)

	e.Roles = normalizeRoles(e.Roles)
	e.CallSign = strings.ToUpper(strings.TrimSpace(e.CallSign))
	roles := strings.Join(e.Roles, ",")
	query := `INSERT INTO users (pid,name,phone,sex,callsign,mdcid,dmrid,gird,address,birthday,introduction,nickname,openid,last_login_ip,last_login_time,
		avatar,status,password,roles, alarm_msg,		
		expire_time,create_time,login_err_times,update_time) 
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,
		CURRENT_TIMESTAMP,0,CURRENT_TIMESTAMP)`

	e.Avatar = conf.WeiXin.AvatarURL

	res, err := db.Exec(query, e.PID, e.Name, e.Phone, e.Sex, e.CallSign, e.MDCID, e.DMRID, e.Gird, e.Address, e.Birthday, e.Introduction, e.NickName, e.OpenID, e.LastLoginIP, e.LastLoginTime,
		e.Avatar, e.Status, password, roles, e.AlarmMsg, e.ExpireTime)
	if err != nil {
		log.Println("add user failed 2, ", err, '\n', query)
		return err
	}

	id, err := res.LastInsertId()

	if err != nil {
		log.Println("add user failed 3, ", err, '\n', query)
		return err
	}

	e.ID = int(id)
	e.userinit()
	if e.Status == 1 {
		userlist.Store(e.CallSign, e)
	}
	if e.MDCID != "" {
		mdcidmap.Store(e.MDCID, e.CallSign)
	}
	if e.DMRID != "" && e.DMRID != "0" {
		dmridmap.Store(e.DMRID, e.CallSign)
	}

	return nil

}

func deleteUser(e *userinfo) {
	if e == nil {
		return
	}

	_, err := db.Exec("delete from users where id=?", e.ID)
	if err != nil {
		log.Println("delete user failed, ", err)
		return
	}

	userlist.Delete(e.CallSign)
	if e.MDCID != "" {
		mdcidmap.Delete(e.MDCID)
	}
	if e.DMRID != "" {
		dmridmap.Delete(e.DMRID)
	}

}

func updateUser(e *userinfo) error {

	old, oldErr := getuserByID(e.ID)

	// 前端列表返回的是脱敏后的手机号/身份证号，带 * 的回传值不写入库，保持原值
	if (strings.Contains(e.Phone, "*") || strings.Contains(e.PID, "*")) && oldErr == nil {
		if strings.Contains(e.Phone, "*") {
			e.Phone = old.Phone
		}
		if strings.Contains(e.PID, "*") {
			e.PID = old.PID
		}
	}

	e.Roles = normalizeRoles(e.Roles)
	e.CallSign = strings.ToUpper(strings.TrimSpace(e.CallSign))
	roles := strings.Join(e.Roles, ",")

	_, err := db.Exec(`update users set name=?,phone=?,sex=?,callsign=?,	mdcid=?,dmrid=?,gird=?,address=?,birthday=?,introduction=?,
		avatar=?,status=?,alarm_msg=?,expire_time=?,update_time=CURRENT_TIMESTAMP,roles=?,pid=?  where id=?`,
		e.Name, e.Phone, e.Sex, e.CallSign, e.MDCID, e.DMRID, e.Gird, e.Address, e.Birthday, e.Introduction, e.Avatar, e.Status, e.AlarmMsg, e.ExpireTime, roles, e.PID, e.ID)
	if err != nil {
		log.Println("update user failed, ", err)
		return err
	}

	if e.Status == 1 {
		_, err := db.Exec("update users set login_err_times=0  where id=?", e.ID)
		if err != nil {
			log.Println("reset user login_err_time failed, ", err)
			return err
		}

	}

	if e.Password != "" {

		password, err := bcrypt.GenerateFromPassword([]byte(e.Password), bcrypt.DefaultCost)

		if err != nil {
			return err
		}
		//	fmt.Println("password:", e.Password, len(e.Password))
		_, err = db.Exec("update users set password=?  where id=?", password, e.ID)
		if err != nil {
			log.Println("update user password failed, ", err)
			return err
		}

	}

	// 清理旧的呼号/MDCID/DMRID 缓存索引，并原地更新内存用户元数据以保留私有房间与在线连接池。
	oldCallsign := e.CallSign
	if oldErr == nil {
		oldCallsign = old.CallSign
		if old.MDCID != "" && old.MDCID != e.MDCID {
			mdcidmap.Delete(old.MDCID)
		}
		if old.DMRID != "" && old.DMRID != e.DMRID {
			dmridmap.Delete(old.DMRID)
		}
		if old.CallSign != "" && old.CallSign != e.CallSign {
			userlist.Delete(old.CallSign)
		}
	}

	if e.Status != 1 {
		userlist.Delete(e.CallSign)
	} else if cached, ok := userlist.Load(oldCallsign); ok {
		cu := cached.(*userinfo)
		userCacheMu.Lock()
		cu.Name = e.Name
		cu.Phone = e.Phone
		cu.Sex = e.Sex
		cu.CallSign = e.CallSign
		cu.MDCID = e.MDCID
		cu.DMRID = e.DMRID
		cu.Gird = e.Gird
		cu.Address = e.Address
		cu.Birthday = e.Birthday
		cu.Introduction = e.Introduction
		cu.Avatar = e.Avatar
		cu.Status = e.Status
		cu.AlarmMsg = e.AlarmMsg
		cu.ExpireTime = e.ExpireTime
		cu.Roles = append([]string(nil), e.Roles...)
		cu.PID = e.PID
		cu.OIDCVirtual = false
		userCacheMu.Unlock()
		if oldCallsign != e.CallSign {
			userlist.Store(e.CallSign, cu)
		}
	} else {
		e.userinit()
		userlist.Store(e.CallSign, e)
	}

	if e.MDCID != "" {
		mdcidmap.Store(e.MDCID, e.CallSign)
	}
	if e.DMRID != "" && e.DMRID != "0" {
		dmridmap.Store(e.DMRID, e.CallSign)
	}

	return nil

}

func updateUseravatar(e *userinfo) error {

	_, err := db.Exec(`update users set avatar=?,   update_time=CURRENT_TIMESTAMP  where id=?`,
		e.Avatar, e.ID)
	if err != nil {
		log.Println("update user failed, ", err)
		return err
	}

	if u, okok := userlist.Load(e.CallSign); okok {
		u.(*userinfo).setAvatar(e.Avatar)
	}

	return nil

}

func updateweixininfo(e wxUserInfo, studentid int) error {

	//'25001'||to_char(now(),'YYMMDDHHMMSS')||to_char(id,'fm00000')||to_char(ceil(random()*(100-1)+1),'fm00')+

	//卡号自动生成， 校区编号+年月日时分秒+学员ID+随机数

	_, err := db.Exec(`UPDATE students set openid=?,avatar=?,nickname=?,update_time=now() where id=?`, e.OpenID, e.Headimgurl, e.NickName, studentid)
	if err != nil {
		log.Println("update Student weixin phonecode, ", err)
		return err
	}

	return nil

}

func updateUserPassword(id int, password string) error {
	if strings.TrimSpace(password) == "" {
		return errors.New("password cannot be empty")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = db.Exec("update users set password=?  where id=?", hash, id)
	if err != nil {
		log.Println("update user password failed, ", err)
		return errors.New("passord update err")
	}

	return nil

}

func updateUserProfile(id int, dmrid string, mdcid string, avatar string, password string) error {
	_, err := db.Exec(`update users set dmrid=?, mdcid=?, avatar=?, update_time=CURRENT_TIMESTAMP where id=?`, dmrid, mdcid, avatar, id)
	if err != nil {
		log.Println("update user profile failed, ", err)
		return err
	}

	if password != "" {
		passwordHash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}

		_, err = db.Exec("update users set password=? where id=?", passwordHash, id)
		if err != nil {
			log.Println("update user profile password failed, ", err)
			return errors.New("passord update err")
		}
	}

	u, err := getuserByID(id)
	if err != nil {
		log.Println("reload user profile failed, ", err)
		return err
	}

	// 原地更新已缓存用户元数据，保留原有私有房间 Groups 与在线连接池，避免改资料踢掉在线设备。
	if oldUser, ok := userlist.Load(u.CallSign); ok {
		old := oldUser.(*userinfo)
		userCacheMu.Lock()
		oldMDC := old.MDCID
		oldDMR := old.DMRID
		old.DMRID = u.DMRID
		old.MDCID = u.MDCID
		old.Avatar = u.Avatar
		old.UpdateTime = u.UpdateTime
		userCacheMu.Unlock()
		if oldMDC != "" && oldMDC != u.MDCID {
			mdcidmap.Delete(oldMDC)
		}
		if oldDMR != "" && oldDMR != u.DMRID {
			dmridmap.Delete(oldDMR)
		}
	} else {
		u.userinit()
		userlist.Store(u.CallSign, u)
	}
	if u.MDCID != "" {
		mdcidmap.Store(u.MDCID, u.CallSign)
	}
	if u.DMRID != "" && u.DMRID != "0" {
		dmridmap.Store(u.DMRID, u.CallSign)
	}

	return nil
}

// verifyUserPassword 校验指定用户的当前密码，修改密码前调用
func verifyUserPassword(id int, password string) error {
	var hash string
	if err := db.QueryRow(`select password from users where id=?`, id).Scan(&hash); err != nil {
		return err
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password))
}
