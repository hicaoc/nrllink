package main

import (
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	publicGroupMap = make(map[int]*group, 1000) //key 房间号
	publicGroupMu  sync.RWMutex
)

func getPublicGroup(id int) (*group, bool) {
	publicGroupMu.RLock()
	g, ok := publicGroupMap[id]
	publicGroupMu.RUnlock()
	return g, ok
}

func setPublicGroup(id int, g *group) {
	publicGroupMu.Lock()
	publicGroupMap[id] = g
	publicGroupMu.Unlock()
}

func deletePublicGroupEntry(id int) {
	publicGroupMu.Lock()
	delete(publicGroupMap, id)
	publicGroupMu.Unlock()
}

func snapshotPublicGroups() []*group {
	publicGroupMu.RLock()
	res := make([]*group, 0, len(publicGroupMap))
	for _, g := range publicGroupMap {
		res = append(res, g)
	}
	publicGroupMu.RUnlock()
	return res
}

func snapshotPublicGroupMap() map[int]*group {
	publicGroupMu.RLock()
	res := make(map[int]*group, len(publicGroupMap))
	for k, v := range publicGroupMap {
		res[k] = v
	}
	publicGroupMu.RUnlock()
	return res
}

const (
	privateGroupMinID  = 1
	privateGroupMaxID  = 3
	reservedGroupMinID = 4
	reservedGroupMaxID = 996
	voiceEchoRoomID    = 998
)

func isPrivateGroupID(groupID int) bool {
	return groupID >= privateGroupMinID && groupID <= privateGroupMaxID
}

func isPublicGroupID(groupID int) bool {
	return groupID == 0 || groupID >= voiceEchoRoomID
}

func isReservedGroupID(groupID int) bool {
	return groupID >= reservedGroupMinID && groupID <= reservedGroupMaxID
}

/*
export const groupTypeOptions = [
  { id: 0, name: '公共房间' },
  { id: 1, name: '中继互联' },
  { id: 2, name: '设备互联' },
  // { id: 3, name: '守听' },
  { id: 4, name: '数模互联' },
  { id: 5, name: '俱乐部' },
  { id: 6, name: '车友会' },
  { id: 7, name: '会议组' },
  { id: 8, name: '私密房间' },
  { id: 100, name: '其他' }
]

*/

type group struct {
	ID                int      `json:"id" db:"id"`
	Name              string   `json:"name" db:"name"`
	Type              int      `json:"type" db:"type"` //1: 私人房间 2：公共房间 3：中继房间 7:会议房间（多人讲话）
	AllowCALLSSIDList []string `json:"allow_callsign_ssid" `
	AllowCALLSSID     string   `db:"allow_callsign_ssid"`
	DevList           []int    `json:"devlist" db:"devlist"`
	//KeepTime     int           `json:"keep_time" db:"keep_time"`
	Password string `json:"-" db:"password"` //群组密码，不参与 JSON 序列化，防止接口泄露
	//Status       int    `json:"status" db:"status"`
	OwerID       int    `json:"ower_id" db:"ower_id"`
	OwerCallsign string `json:"callsign" db:"callsign"`

	//MasterServer int    `json:"master_server" db:"master_server"`
	//SlaveServer  int    `json:"slave_server" db:"slave_server"`
	CreateTime string `json:"create_time" db:"create_time"`
	UpdateTime string `json:"update_time" db:"update_time"`
	Note       string `json:"note" db:"note"`
	connPool   *currentConnPool
	devMu      sync.RWMutex
	devMap     map[int]*deviceInfo //key: 设备ID
	//OutDevMap       map[string]*deviceInfo `json:"out_dev_map"` //callsign+ssid
	OnlineDevNumber int `json:"online_dev_number"`
	TotalDevNumber  int `json:"total_dev_number"`
	Recorder        int `json:"recored"`
	Timer           *time.Timer
	metaMu          sync.RWMutex
	mixMu           sync.Mutex
	ticker          *time.Ticker
	mixStop         chan struct{}
}

func (p *group) snapshotMeta() (name string, gtype int, online int, total int) {
	p.metaMu.RLock()
	name = p.Name
	gtype = p.Type
	online = p.OnlineDevNumber
	total = p.TotalDevNumber
	p.metaMu.RUnlock()
	return
}

func (p *group) getType() int {
	p.metaMu.RLock()
	t := p.Type
	p.metaMu.RUnlock()
	return t
}

func (p *group) getDevCounts() (online int, total int) {
	p.metaMu.RLock()
	online = p.OnlineDevNumber
	total = p.TotalDevNumber
	p.metaMu.RUnlock()
	return
}

func (p *group) setDevCounts(online, total int) {
	p.metaMu.Lock()
	p.OnlineDevNumber = online
	p.TotalDevNumber = total
	p.metaMu.Unlock()
}

func (p *group) getAllowCALLSSIDList() []string {
	p.metaMu.RLock()
	list := append([]string(nil), p.AllowCALLSSIDList...)
	p.metaMu.RUnlock()
	return list
}

// MarshalJSON 读取受 metaMu 保护的元数据快照再序列化，消除 HTTP 列表与后台巡检/改组的 Data Race。
func (p *group) MarshalJSON() ([]byte, error) {
	if p == nil {
		return []byte("null"), nil
	}
	type groupJSON struct {
		ID                int         `json:"id"`
		Name              string      `json:"name"`
		Type              int         `json:"type"`
		AllowCALLSSIDList []string    `json:"allow_callsign_ssid"`
		AllowCALLSSID     string      `json:"AllowCALLSSID"`
		DevList           []int       `json:"devlist"`
		OwerID            int         `json:"ower_id"`
		OwerCallsign      string      `json:"callsign"`
		CreateTime        string      `json:"create_time"`
		UpdateTime        string      `json:"update_time"`
		Note              string      `json:"note"`
		OnlineDevNumber   int         `json:"online_dev_number"`
		TotalDevNumber    int         `json:"total_dev_number"`
		Recorder          int         `json:"recored"`
		Timer             *time.Timer `json:"Timer"`
	}
	p.metaMu.RLock()
	snap := groupJSON{
		ID:                p.ID,
		Name:              p.Name,
		Type:              p.Type,
		AllowCALLSSIDList: append([]string(nil), p.AllowCALLSSIDList...),
		AllowCALLSSID:     p.AllowCALLSSID,
		DevList:           append([]int(nil), p.DevList...),
		OwerID:            p.OwerID,
		OwerCallsign:      p.OwerCallsign,
		CreateTime:        p.CreateTime,
		UpdateTime:        p.UpdateTime,
		Note:              p.Note,
		OnlineDevNumber:   p.OnlineDevNumber,
		TotalDevNumber:    p.TotalDevNumber,
		Recorder:          p.Recorder,
		Timer:             p.Timer,
	}
	p.metaMu.RUnlock()
	return jsonextra.Marshal(snap)
}

func (p *group) setDevice(id int, dev *deviceInfo) {
	p.devMu.Lock()
	if p.devMap == nil {
		p.devMap = make(map[int]*deviceInfo, 10)
	}
	p.devMap[id] = dev
	p.devMu.Unlock()
}

func (p *group) deleteDevice(id int) {
	p.devMu.Lock()
	delete(p.devMap, id)
	p.devMu.Unlock()
}

func (p *group) deviceCount() int {
	p.devMu.RLock()
	n := len(p.devMap)
	p.devMu.RUnlock()
	return n
}

func (p *group) snapshotDevices() []*deviceInfo {
	p.devMu.RLock()
	res := make([]*deviceInfo, 0, len(p.devMap))
	for _, dev := range p.devMap {
		res = append(res, dev)
	}
	p.devMu.RUnlock()
	return res
}

func (p *group) String() string {
	name, gtype, _, _ := p.snapshotMeta()
	return fmt.Sprintf("id:%v,name:%v,type:%v ", p.ID, name, gtype)
}

func (p *group) startMixPCM() {
	p.mixMu.Lock()
	defer p.mixMu.Unlock()
	if p.ticker != nil {
		return
	}
	ticker := time.NewTicker(20000 * time.Microsecond)
	stop := make(chan struct{})
	p.ticker = ticker
	p.mixStop = stop
	go p.mixPCM(ticker, stop)
}

func (p *group) stopMixPCM() {
	p.mixMu.Lock()
	defer p.mixMu.Unlock()
	if p.ticker != nil {
		p.ticker.Stop()
		p.ticker = nil
	}
	if p.mixStop != nil {
		close(p.mixStop)
		p.mixStop = nil
	}
}

func (p *group) mixPCM(ticker *time.Ticker, stop chan struct{}) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("mixPCM panic recovered (group=%d): %v\n%s", p.ID, r, debug.Stack())
		}
	}()
	if ticker == nil || stop == nil {
		return
	}

	pcm := make([]int, 160)
	globalPCM := make([]int16, 160)
	globalG711 := make([]byte, 160)
	newG711 := make([]byte, 160)
	data := make([]byte, 160)

	globalPacket := encodeNRL21("MEETLY", 201, 1, 201, 0, data)
	speakerPacket := encodeNRL21("MEETLY", 201, 1, 201, 0, data)
	speakerB_Packet := encodeNRL21("MEETLY", 201, 1, 201, 0, data)

	log.Println("mixPCM:", "p:", p)

	type activeSpeaker struct {
		dev    *deviceInfo
		rawPCM []int16
	}
	speakers := make([]activeSpeaker, 0, 10)
	speakerMap := make(map[*deviceInfo][]int16, 10)

	for {
		select {
		case <-ticker.C:
		case <-stop:
			return
		}

		if globelconn == nil {
			continue
		}

		speakers = speakers[:0]
		clear(speakerMap)
		for i := range pcm {
			pcm[i] = 0
		}

		devConnList := p.connPool.snapshotList()
		if len(devConnList) <= 2 {
			continue
		}

		// 1. 收集发言者数据：从设备缓存取 160 个 PCM 样本，不足则跳过（完全使用协程局部变量，不写共享字段）
		for _, vv := range devConnList {
			vv.pcmMu.Lock()
			if len(vv.pcmBuf) >= 160 {
				frame := append([]int16(nil), vv.pcmBuf[:160]...)
				n := copy(vv.pcmBuf, vv.pcmBuf[160:])
				vv.pcmBuf = vv.pcmBuf[:n]
				vv.pcmMu.Unlock()
				speakers = append(speakers, activeSpeaker{vv, frame})
				speakerMap[vv] = frame
			} else {
				vv.pcmMu.Unlock()
			}
		}

		numbs := len(speakers)
		if numbs == 0 {
			continue
		}

		// 2. 策略优化
		if numbs == 1 {
			// --- 单人发言 ---
			copy(globalPacket[48:], pcmToG711(speakers[0].rawPCM))
			callWSHub.publishPCMFrame(p, "", 0, speakers[0].rawPCM, time.Now(), wsSpeaker{
				Callsign: speakers[0].dev.CallSign,
				SSID:     speakers[0].dev.SSID,
			})

			for _, vv := range devConnList {
				addr, _, localIP, oob := vv.getUDPEndpoint()
				if addr == nil || speakerMap[vv] != nil {
					continue
				}
				if (vv.getStatus()&2) == 2 || vv.getDevModel() == 255 {
					continue
				}
				writeUDPPacketWithOOB(globelconn, globalPacket, addr, localIP, oob)
			}
		} else {
			// --- 多人混音处理 ---
			for _, s := range speakers {
				for i, v := range s.rawPCM {
					pcm[i] += int(v)
				}
			}

			// 计算全局混合音（给普通听众）
			for i, v := range pcm {
				if v > 32767 {
					v = 32767
				} else if v < -32768 {
					v = -32768
				}
				globalPCM[i] = int16(v)
				globalG711[i] = Linear2Alaw(globalPCM[i])
			}
			copy(globalPacket[48:], globalG711)
			wsSpeakers := make([]wsSpeaker, 0, len(speakers))
			for _, speaker := range speakers {
				wsSpeakers = append(wsSpeakers, wsSpeaker{
					Callsign: speaker.dev.CallSign,
					SSID:     speaker.dev.SSID,
				})
			}
			callWSHub.publishPCMFrame(p, "", 0, globalPCM, time.Now(), wsSpeakers...)

			if numbs == 2 {
				// --- 双人对讲互传优化 ---
				copy(speakerPacket[48:], pcmToG711(speakers[1].rawPCM))   // A 听 B
				copy(speakerB_Packet[48:], pcmToG711(speakers[0].rawPCM)) // B 听 A

				for _, vv := range devConnList {
					addr, _, localIP, oob := vv.getUDPEndpoint()
					if addr == nil || (vv.getStatus()&2) == 2 || vv.getDevModel() == 255 {
						continue
					}
					switch vv.CallSignSSID {
					case speakers[0].dev.CallSignSSID:
						writeUDPPacketWithOOB(globelconn, speakerPacket, addr, localIP, oob)
					case speakers[1].dev.CallSignSSID:
						writeUDPPacketWithOOB(globelconn, speakerB_Packet, addr, localIP, oob)
					default:
						writeUDPPacketWithOOB(globelconn, globalPacket, addr, localIP, oob)
					}
				}
			} else {
				// --- 3人及以上标准混音 ---
				for _, vv := range devConnList {
					addr, _, localIP, oob := vv.getUDPEndpoint()
					if addr == nil || (vv.getStatus()&2) == 2 || vv.getDevModel() == 255 {
						continue
					}
					if selfPCM, speaking := speakerMap[vv]; speaking {
						for i, v := range pcm {
							v -= int(selfPCM[i])
							if v > 32767 {
								v = 32767
							} else if v < -32768 {
								v = -32768
							}
							newG711[i] = Linear2Alaw(int16(v))
						}
						copy(speakerPacket[48:], newG711)
						writeUDPPacketWithOOB(globelconn, speakerPacket, addr, localIP, oob)
					} else {
						writeUDPPacketWithOOB(globelconn, globalPacket, addr, localIP, oob)
					}
				}
			}
		}
	}
}

func convertStr2IntArray(str string) []int {
	s := strings.Split(str, ",")

	res := make([]int, len(s))
	for i, v := range s {

		res[i], _ = strconv.Atoi(v)

	}
	return res

}

func convertIntArray2Str(gp []int) string {

	res := make([]string, len(gp))
	for i, v := range gp {

		res[i] = strconv.Itoa(v)

	}
	return strings.Join(res, ",")

}

func initPublicGroup() {

	pg0 := &group{
		ID:           0,
		Name:         "公共大厅",
		OwerCallsign: "default",
		connPool:     &currentConnPool{devConnMap: make(map[string]*deviceInfo)},
		devMap:       make(map[int]*deviceInfo, 10),
		CreateTime:   time.Now().Format("2006-01-02 15:04:05"),
		UpdateTime:   time.Now().Format("2006-01-02 15:04:05"),
	}

	setPublicGroup(0, pg0)

	pg998 := &group{
		ID:           voiceEchoRoomID,
		Name:         "鹦鹉房间",
		OwerCallsign: "default",
		connPool:     &currentConnPool{devConnMap: make(map[string]*deviceInfo)},
		devMap:       make(map[int]*deviceInfo, 10),
		CreateTime:   time.Now().Format("2006-01-02 15:04:05"),
		UpdateTime:   time.Now().Format("2006-01-02 15:04:05"),
	}

	setPublicGroup(voiceEchoRoomID, pg998)

	pg999 := &group{
		ID:           999,
		Name:         "全网互联",
		OwerCallsign: "default",
		connPool:     &currentConnPool{devConnMap: make(map[string]*deviceInfo)},
		devMap:       make(map[int]*deviceInfo, 10),
		CreateTime:   time.Now().Format("2006-01-02 15:04:05"),
		UpdateTime:   time.Now().Format("2006-01-02 15:04:05"),
	}

	setPublicGroup(999, pg999)

	rows, err := db.Query(
		`SELECT 
			id,
			name,
			type,
			callsign,
			password,
			ower_id,
			allow_callsign_ssid,
			devlist, 
			create_time,update_time,note
		from  public_groups `)

	if err != nil {
		log.Println("query all public group list  err:", err)
		return
	}
	defer rows.Close()

	var devlist string

	for rows.Next() {
		pg := &group{}
		err := rows.Scan(
			&pg.ID,
			&pg.Name,
			&pg.Type,
			&pg.OwerCallsign,
			&pg.Password,
			&pg.OwerID,
			&pg.AllowCALLSSID,
			&devlist,
			&pg.CreateTime,
			&pg.UpdateTime,
			&pg.Note)
		if err != nil {
			log.Println("query  all public group rows err:", err)
			continue
		}
		// IDs below 998 do not belong to public_groups; built-in rooms cannot
		// be replaced by database rows.
		if !isPublicGroupID(pg.ID) || pg.ID == 0 || pg.ID == voiceEchoRoomID || pg.ID == 999 {
			continue
		}

		pg.DevList = convertStr2IntArray(devlist)

		if pg.AllowCALLSSID == "" {
			pg.AllowCALLSSIDList = []string{}
		} else {
			pg.AllowCALLSSIDList = strings.Split(pg.AllowCALLSSID, ",")

		}

		pg.connPool = &currentConnPool{devConnMap: make(map[string]*deviceInfo)}

		pg.devMap = make(map[int]*deviceInfo, 10)

		// 类型为3的公共组，只能一个设备转发，用于中继收听

		//pg.connPool.allowCALLSSID = pg.AllowCALLSSIDList

		setPublicGroup(pg.ID, pg)

		if pg.Type == 7 {
			pg.startMixPCM()
		}

		fmt.Println("pg:", pg)

	}
	if err := rows.Err(); err != nil {
		log.Println("iterate all public group rows err:", err)
	}

	//fmt.Println("publicGroupMap:", publicGroupMap)

}

type minigroup struct {
	ID              int    `json:"id"`
	Name            string `json:"name"`
	Type            int    `json:"type"`
	OnlineDevNumber int    `json:"online_dev_number"`
	TotalDevNumber  int    `json:"total_dev_number"`
}

func getUserGroupList(u *userinfo) []minigroup {

	grouplist := make([]minigroup, 0)

	if user, okok := userlist.Load(u.CallSign); okok {
		gp1 := user.(*userinfo).Groups[1]
		gp2 := user.(*userinfo).Groups[2]
		gp3 := user.(*userinfo).Groups[3]

		g1 := minigroup{
			ID:              1,
			Name:            gp1.Name,
			Type:            gp1.Type,
			OnlineDevNumber: gp1.OnlineDevNumber,
			TotalDevNumber:  gp1.TotalDevNumber,
		}

		g2 := minigroup{
			ID:              2,
			Name:            gp2.Name,
			Type:            gp2.Type,
			OnlineDevNumber: gp2.OnlineDevNumber,
			TotalDevNumber:  gp2.TotalDevNumber,
		}

		g3 := minigroup{
			ID:              3,
			Name:            gp3.Name,
			Type:            gp3.Type,
			OnlineDevNumber: gp3.OnlineDevNumber,
			TotalDevNumber:  gp3.TotalDevNumber,
		}

		grouplist = append(grouplist, g1)
		grouplist = append(grouplist, g2)
		grouplist = append(grouplist, g3)

	} else {
		log.Println("user not found")
	}

	return grouplist

}

func getMiniGroupList(u *userinfo) []minigroup {

	grouplist := getUserGroupList(u)

	for _, v := range snapshotPublicGroups() {

		g := minigroup{
			ID:              v.ID,
			Name:            v.Name,
			Type:            v.Type,
			OnlineDevNumber: v.OnlineDevNumber,
			TotalDevNumber:  v.TotalDevNumber,
		}
		grouplist = append(grouplist, g)

	}

	sort.Slice(grouplist, func(i, j int) bool {
		return grouplist[i].ID < grouplist[j].ID
	})

	return grouplist
}

func getGroup(name string) (pg *group) {
	pg = &group{}
	var devlist string

	row := db.QueryRow(`select 
	id,
	name,
	type,
	callsign,
	ower_id,
	password,
	allow_callsign_ssid,
	devlist, 
	create_time,update_time,note 
	FROM public_groups  where name=?`, name)
	err := row.Scan(
		&pg.ID,
		&pg.Name,
		&pg.Type,
		&pg.OwerCallsign,
		&pg.OwerID,
		&pg.Password,
		&pg.AllowCALLSSID,
		&devlist,
		//&pg.MasterServer,
		//&pg.SlaveServer,
		&pg.CreateTime,
		&pg.UpdateTime,
		&pg.Note)
	if err != nil {
		log.Println("get group by name err:", err, name)
		return nil
	}

	if pg.AllowCALLSSID == "" {
		pg.AllowCALLSSIDList = []string{}
	} else {
		pg.AllowCALLSSIDList = strings.Split(pg.AllowCALLSSID, ",")

	}

	pg.DevList = convertStr2IntArray(devlist)
	return pg

}

func getGroupByID(id int) *group {
	var devlist string
	pg := &group{}
	row := db.QueryRow(`SELECT id,name,type,callsign,password,ower_id,allow_callsign_ssid,devlist,create_time,update_time,note FROM public_groups WHERE id=?`, id)
	err := row.Scan(
		&pg.ID,
		&pg.Name,
		&pg.Type,
		&pg.OwerCallsign,
		&pg.Password,
		&pg.OwerID,
		&pg.AllowCALLSSID,
		&devlist,
		&pg.CreateTime,
		&pg.UpdateTime,
		&pg.Note)
	if err != nil {
		log.Println("query public group by id err:", err, id)
		return nil
	}
	if pg.AllowCALLSSID == "" {
		pg.AllowCALLSSIDList = []string{}
	} else {
		pg.AllowCALLSSIDList = strings.Split(pg.AllowCALLSSID, ",")
	}
	pg.DevList = convertStr2IntArray(devlist)
	return pg
}

func changeDevGroup(dev *deviceInfo, groupid int) (group string, err error) {
	if dev == nil {
		return "", fmt.Errorf("device is nil")
	}
	// 设备级串行锁，消除并发切组与幽灵成员竞态
	dev.groupChangeMu.Lock()
	defer dev.groupChangeMu.Unlock()

	// 统一强制执行 200/255 互联设备与 999 全网通房间隔离规则
	devModel := dev.getDevModel()
	if (devModel == 255 || dev.SSID == 255) && groupid != 999 {
		return "", fmt.Errorf("255 device must stay in group 999")
	}
	if devModel == 200 && groupid == 999 {
		return "", fmt.Errorf("200 device cannot join group 999")
	}

	// 在移出原房间前验证目标，避免目标属于保留号段或不存在时改变设备状态。
	if isPublicGroupID(groupid) {
		g, ok := getPublicGroup(groupid)
		if !ok {
			return "", fmt.Errorf("group not found")
		}
		allowList := g.getAllowCALLSSIDList()
		if len(allowList) > 0 && !slices.Contains(allowList, dev.CallSignSSID) {
			return "", fmt.Errorf("group not allow this callsign")
		}
	} else if isPrivateGroupID(groupid) {
		user, ok := userlist.Load(dev.CallSign)
		if !ok {
			return "", fmt.Errorf("user not found")
		}
		if _, exists := user.(*userinfo).Groups[groupid]; !exists {
			return "", fmt.Errorf("private group not found")
		}
	} else {
		return "", fmt.Errorf("reserved or invalid group")
	}

	devAddr, devAddrStr := dev.getUDPAddr()
	oldGroupID := dev.getGroupID()

	// 先更新设备目标组号，避免在途旧房间心跳包继续把设备塞回旧 connPool
	dev.setGroupID(groupid)

	// 从之前的组删除（旧组已不存在时容错跳过，不再困死设备）
	if isPublicGroupID(oldGroupID) {
		if g, ok := getPublicGroup(oldGroupID); ok {
			if devAddr != nil {
				g.connPool.removeDevice(devAddrStr)
			}
			g.deleteDevice(dev.ID)
		}
	} else if isPrivateGroupID(oldGroupID) {
		if user, okok := userlist.Load(dev.CallSign); okok {
			if oldGroup, exists := user.(*userinfo).Groups[oldGroupID]; exists {
				oldGroup.deleteDevice(dev.ID)
				if devAddr != nil {
					oldGroup.connPool.removeDevice(devAddrStr)
				}
			}
		}
	}

	// 加入新的组
	if isPublicGroupID(groupid) {
		if g, ok := getPublicGroup(groupid); ok {
			g.setDevice(dev.ID, dev)
			if devAddr != nil && dev.isOnline() {
				g.connPool.ensureDevice(devAddrStr, dev)
			}
			gName, _, _, _ := g.snapshotMeta()
			group = strconv.Itoa(g.ID) + gName
		} else {
			return "", fmt.Errorf("group not found")
		}
	} else if isPrivateGroupID(groupid) {
		if user, okok := userlist.Load(dev.CallSign); okok {
			privateGroup, exists := user.(*userinfo).Groups[groupid]
			if !exists {
				return "", fmt.Errorf("private group not found")
			}
			privateGroup.setDevice(dev.ID, dev)
			if devAddr != nil && dev.isOnline() {
				privateGroup.connPool.ensureDevice(devAddrStr, dev)
			}
			gName, _, _, _ := privateGroup.snapshotMeta()
			group = strconv.Itoa(privateGroup.ID) + gName
		} else {
			return "", fmt.Errorf("user not found")
		}
	} else {
		return "", fmt.Errorf("reserved or invalid group")
	}

	return

}

func addPublicGroup(pg *group) error {

	pg.AllowCALLSSID = strings.Join(pg.AllowCALLSSIDList, ",")

	var devllist = convertIntArray2Str(pg.DevList)
	query := `INSERT INTO public_groups (name,type,allow_callsign_ssid,callsign,ower_id,password,devlist,
		note,create_time,update_time	) 
	VALUES (?,?,?,?,?,?,?,?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`

	res, err := db.Exec(query, pg.Name, pg.Type, pg.AllowCALLSSID, pg.OwerCallsign, pg.OwerID, pg.Password, devllist,
		pg.Note)

	if err != nil {
		log.Println("add public group failed, ", err, '\n', query)
		return err
	}

	var newpg *group
	if id, idErr := res.LastInsertId(); idErr == nil && id > 0 {
		newpg = getGroupByID(int(id))
	}
	if newpg == nil {
		newpg = getGroup(pg.Name)
	}
	if newpg == nil {
		return fmt.Errorf("群组添加失败")
	}
	if _, ok := getPublicGroup(newpg.ID); !ok {
		newpg.connPool = &currentConnPool{devConnMap: make(map[string]*deviceInfo)}
		newpg.devMap = make(map[int]*deviceInfo, 10)
		if newpg.Type == 7 {
			newpg.startMixPCM()
		}
		setPublicGroup(newpg.ID, newpg)
	}

	return nil

}

func updatePublicGroup(pg *group) error {

	pg.AllowCALLSSID = strings.Join(pg.AllowCALLSSIDList, ",")

	// Password 不再随接口返回，前端提交空密码表示不修改，从数据库取回旧值
	if pg.Password == "" {
		if err := db.QueryRow(`select password from public_groups where id=?`, pg.ID).Scan(&pg.Password); err != nil {
			log.Println("get old group password failed:", err)
			return err
		}
	}

	_, err := db.Exec(`update public_groups set name=?, type=?, allow_callsign_ssid=?, password=?, 
	 note=?,  update_time=CURRENT_TIMESTAMP  where id=?`,
		pg.Name, pg.Type, pg.AllowCALLSSID, pg.Password, pg.Note, pg.ID)

	if err != nil {
		log.Println("update public group failed, ", err)
		return err
	}

	if p, ok := getPublicGroup(pg.ID); ok {
		p.metaMu.Lock()
		oldType := p.Type
		p.Name = pg.Name
		p.Type = pg.Type
		p.Note = pg.Note
		p.UpdateTime = time.Now().Format("2006-01-02 15:04:05")
		p.AllowCALLSSID = pg.AllowCALLSSID
		p.AllowCALLSSIDList = append([]string(nil), pg.AllowCALLSSIDList...)
		p.Password = pg.Password
		p.metaMu.Unlock()

		// 类型从其他改成 7，需要启动 mixPCM；从 7 改为其他需要停止 mixPCM
		if pg.Type == 7 && oldType != 7 {
			p.startMixPCM()
		}
		if pg.Type != 7 && oldType == 7 {
			p.stopMixPCM()
		}
		callWSHub.revokeUnauthorizedSubscriptions(p)
	}

	return nil

}

func deletePublicGroup(pg *group) error {
	if pg == nil || pg.ID < 1000 {
		return fmt.Errorf("内置公共房间不可删除")
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE devices SET group_id=0, update_time=CURRENT_TIMESTAMP WHERE group_id=?`, pg.ID); err != nil {
		log.Println("migrate devices before deleting public group failed:", err)
		return err
	}
	if _, err := tx.Exec(`DELETE FROM public_groups WHERE id=?`, pg.ID); err != nil {
		log.Println("delete public group failed, ", err)
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	// 将原房间内内存设备迁回 0 号公共大厅，避免设备成为孤儿或无法切组
	if p, ok := getPublicGroup(pg.ID); ok {
		for _, dev := range p.snapshotDevices() {
			if _, err := changeDevGroup(dev, 0); err != nil {
				log.Printf("migrate device %s from deleted group %d to 0 failed: %v", dev.CallSignSSID, pg.ID, err)
			}
		}
		p.stopMixPCM()
	}

	deletePublicGroupEntry(pg.ID)
	callWSHub.onPublicGroupRemoved(pg.ID)

	return nil

}

func getGroupListForDevice(packet []byte) []byte {

	grouplist := make([]minigroup, 0)

	for _, v := range snapshotPublicGroups() {
		name, gtype, online, total := v.snapshotMeta()
		g := minigroup{
			ID:              v.ID,
			Name:            name,
			Type:            gtype,
			OnlineDevNumber: online,
			TotalDevNumber:  total,
		}
		grouplist = append(grouplist, g)

	}

	sort.Slice(grouplist, func(i, j int) bool {
		return grouplist[i].ID < grouplist[j].ID
	})

	csv := make([]string, len(grouplist))

	for i, group := range grouplist {
		csv[i] = fmt.Sprintf("%d,%s", group.ID, group.Name)
	}

	output := strings.Join(csv, "\n")

	resp := make([]byte, len(packet)+len(output))
	copy(resp, packet)
	copy(resp[len(packet):], output)

	return resp

}
