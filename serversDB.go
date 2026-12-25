package main

import (
	"database/sql"
	"fmt"
	"log"
	"net"
)

//var ServersMap = make(map[int]*Server, 1000) //key 房间号

type Server struct {
	ID         int    `json:"id" db:"id"`
	Name       string `json:"name" db:"name"`
	ServerType int    `json:"server_type" db:"server_type"` //服务器类型： 物理机，虚拟机，树莓派等
	JoinKey    string `json:"join_key" db:"join_key"`
	CpuType    int    `json:"cpu_type" db:"cpu_type"`
	MemSize    int    `json:"mem_size" db:"mem_size"`
	InputRate  int    `json:"input_rate" db:"input_rate"`
	OuputRate  int    `json:"output_rate" db:"output_rate"`
	Providers  string `json:"providers"`              //电信，联通，移动，其他
	NetCard    string `json:"netcard" db:"netcard"`   //网卡
	IPType     int    `json:"ip_type" db:"ip_type"`   //动态，静态，是否经过nat
	IPAddr     string `json:"ip_addr" db:"ip_addr"`   //动态IP可以写0.0.0.0
	UDPPort    string `json:"udp_port" db:"udp_port"` //服务端口
	//UDPAddr    *net.UDPAddr
	DNSName string `json:"dns_name" db:"dns_name"` //域名
	//GroupList  []int  `json:"group_list" `            //服务器负责的群组列表
	//DevMap       map[int]*deviceInfo `json:"devmap" `                          //key: 设备列表
	//ISOnline     bool   `json:"is_online"`                        //服务器是否在线
	Status       int    `json:"status" db:"status"`               //1 启动  2 关闭
	OwerID       int    `json:"ower_id" db:"ower_id"`             //谁的服务器
	OwerCallsign string `json:"ower_callsign" db:"ower_callsign"` //服务器所有者呼号
	CreateTime   string `json:"create_time" db:"create_time"`
	UpdateTime   string `json:"update_time" db:"update_time"`
	//udpSocket    *net.UDPConn
	Note string `json:"note" db:"note"`
}

func (p *Server) String() string {

	return fmt.Sprintf("id:%v,name:%v,cputype:%v,status:%v", p.ID, p.Name, p.CpuType, p.Status)

}

func (p *Server) Start() error {
	//创建到服务器的连接
	addr, err := net.ResolveUDPAddr("udp", p.IPAddr+":"+p.UDPPort)
	if err != nil {
		log.Printf("Failed to resolve UDP address for server %d: %v", p.ID, err)
		return err
	}

	log.Printf("UDP connection established for server %d to %s", p.ID, addr)

	if dev, ok := getDevByCallsignSSID(p.OwerCallsign + "-200"); ok {

		if dev.hasUDPSocket() {
			log.Println("device Already started:", p.OwerCallsign, 200)
			return nil
		}

		dev.setUDPAddr(addr)
		dev.stateMu.Lock()
		dev.DevModel = 200
		dev.SSID = 200
		dev.Priority = 100
		dev.stateMu.Unlock()

		dev.startHeartbeat(globelconn)

		log.Println("start device", p.OwerCallsign, 200)

		return nil

	}

	dev, err := getDevice(p.OwerCallsign, 200)
	if err != nil && err != sql.ErrNoRows {
		log.Printf("Failed to get device for server %d %v-200: %v", p.ID, p.OwerCallsign, err)
		return fmt.Errorf("get device error")
	}

	if dev == nil || dev.ID == 0 {

		fmt.Println("start device", p.OwerCallsign, 200)

		dev = &deviceInfo{
			Name:      p.IPAddr + ":" + p.UDPPort,
			CallSign:  p.OwerCallsign,
			SSID:      200,
			Priority:  100,
			DevModel:  200,
			pcmBuffer: make([]int, 1500),
			DMRID:     0,
			Note:      "server"}
		dev.setUDPAddr(addr)

		err = addDevice(dev)
		if err != nil {
			log.Printf("Failed to add dev: %v", err)
			return fmt.Errorf("add device error")
		}

		fmt.Println("add device", p.OwerCallsign, 200)

		dev, err = getDevice(p.OwerCallsign, 200)
		if err != nil {
			log.Printf("Failed to get device for server %d %v-200: %v", p.ID, p.OwerCallsign, err)
			return fmt.Errorf("get device error")
		}

		dev.setUDPAddr(addr)
		dev.setDevModel(200)

		setDevByCallsignSSID(p.OwerCallsign+"-200", dev)

		if pg0, ok := getPublicGroup(0); ok {

			pg0.setDevice(dev.ID, dev)

		}

		dev.startHeartbeat(globelconn)

	}

	return nil

}

func (p *Server) Stop() {

	if dev, ok := getDevByCallsignSSID(p.OwerCallsign + "-200"); ok {

		dev.stopHeartbeat()

		//dev.ISOnline = false
		// dev.udpAddr = nil
		// time.Sleep(1 * time.Second)
		// dev.ISOnline = false
		// time.Sleep(1 * time.Second)
		// dev.ISOnline = false
		// time.Sleep(1 * time.Second)
		// dev.ISOnline = false

		fmt.Println("stop server hearbeard:", p.OwerCallsign, 200)

	} else {
		fmt.Println("stop server hearbeard err: server not start :", p.OwerCallsign, 200)
	}

	//断开到服务器的udp连接

}

func queryServers() (serverlist []*Server) {
	serverlist = make([]*Server, 0)

	query := `SELECT id,
		name,
		join_key,
		cpu_type,
		mem_size,
		input_rate,
		output_rate,
		netcard,
		ip_type,
		ip_addr,
		udp_port,
		dns_name,
		server_type,
		
		status,
		ower_id,
		ower_callsign,
		create_time,
		update_time 
	FROM servers`

	rows, err := db.Query(query)

	if err != nil {
		log.Println("query all server list  err:", err)
		return serverlist
	}
	defer rows.Close()

	for rows.Next() {

		pg := &Server{}
		err := rows.Scan(
			&pg.ID,
			&pg.Name,
			&pg.JoinKey,
			&pg.CpuType,
			&pg.MemSize,
			&pg.InputRate,
			&pg.OuputRate,
			&pg.NetCard,
			&pg.IPType,
			&pg.IPAddr,
			&pg.UDPPort,
			&pg.DNSName,
			&pg.ServerType,

			&pg.Status,
			&pg.OwerID,
			&pg.OwerCallsign,
			&pg.CreateTime,
			&pg.UpdateTime)
		if err != nil {
			log.Println("query  server rows err:", err)
			continue
		}

		// if pg.Status == 1 {
		// 	pg.Start()

		// } else {
		// 	go pg.Stop()
		// }

		serverlist = append(serverlist, pg)

	}
	if err := rows.Err(); err != nil {
		log.Println("iterate server rows err:", err)
	}

	return serverlist

}

func GetServer(id int) (server *Server) {

	query := `SELECT id,
		name,
		join_key,
		cpu_type,
		mem_size,
		input_rate,
		output_rate,
		netcard,
		ip_type,
		ip_addr,
		udp_port,
		dns_name,
		server_type,
		
		status,
		ower_id,
		ower_callsign,
		create_time,
		update_time 
	FROM servers where id=?`

	pg := &Server{}

	err := db.QueryRow(query, id).Scan(&pg.ID,
		&pg.Name,
		&pg.JoinKey,
		&pg.CpuType,
		&pg.MemSize,
		&pg.InputRate,
		&pg.OuputRate,
		&pg.NetCard,
		&pg.IPType,
		&pg.IPAddr,
		&pg.UDPPort,
		&pg.DNSName,
		&pg.ServerType,

		&pg.Status,
		&pg.OwerID,
		&pg.OwerCallsign,
		&pg.CreateTime,
		&pg.UpdateTime)
	if err != nil {
		if err == sql.ErrNoRows {
			log.Printf("No record found with ID %d", id)
		} else {
			log.Printf("Failed to query server %d: %v", id, err)
		}
		return
	}

	return pg

}

// func addDevToServer(dev *deviceInfo, Serversid int) (err error) {

// 	//从之前的服务器

// 	if g, ok := ServersMap[dev.ID]; ok {
// 		delete(g.DevMap, dev.ID)
// 	}

// 	//加入新的服务器

// 	if g, ok := ServersMap[dev.ID]; ok {
// 		dev.ID = Serversid
// 		g.DevMap[dev.ID] = dev

// 	}

// 	return

// }

// func delDevFromGroup(dev *deviceInfo) (err error) {

// 	if g, ok := ServersMap[dev.ServersID]; ok {
// 		delete(g.DevMap, dev.ID)
// 		dev.GroupID = 0
// 	}

// 	return

// }

// func (u *userinfo) addGroupToServer(dev *deviceInfo, roomid int) (err error) {

// 	//加入新的组

// 	if g, ok := u.DevList[dev.ID]; ok {

// 		g.GroupID = roomid

// 	} else {

// 		dev.GroupID = roomid

// 		u.DevList[dev.ID] = dev

// 	}

// 	return

// }

func addServers(s *Server) error {

	//	fmt.Println("user:", e)
	query := `INSERT INTO servers (name,join_key,cpu_type,mem_size,input_rate,output_rate,netcard,
		ip_type,ip_addr,udp_port,dns_name,server_type,ower_id,ower_callsign,status,note,create_time,update_time) 
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP) `

	resault, err := db.Exec(query,
		s.Name, s.JoinKey, s.CpuType, s.MemSize, s.InputRate, s.OuputRate, s.NetCard,
		s.IPType, s.IPAddr, s.UDPPort, s.DNSName, s.ServerType, s.OwerID, s.OwerCallsign, s.Status, s.Note)

	if err != nil {
		log.Println("add server failed, ", err, '\n', query)
		return err
	} else {
		fmt.Println("resault:", resault)
	}

	switch s.Status {
	case 1:
		s.Start()

	case 2:
		go s.Stop()
	}

	return nil

}

func updateServer(s *Server) error {

	//oldserver := getServer(s.ID)

	_, err := db.Exec(`update servers set name=?,cpu_type=?,mem_size=?,input_rate=?,output_rate=?,netcard=?,
	ip_type=?,ip_addr=?,udp_port=?,dns_name=?,server_type=?,ower_id=?,ower_callsign=?,status=?,note=?,join_key=?,update_time=CURRENT_TIMESTAMP where id=?`,
		s.Name, s.CpuType, s.MemSize, s.InputRate, s.OuputRate, s.NetCard,
		s.IPType, s.IPAddr, s.UDPPort, s.DNSName, s.ServerType, s.OwerID, s.OwerCallsign, s.Status, s.Note, s.JoinKey, s.ID)
	if err != nil {
		log.Println("update server failed, ", err)
		return err
	}
	// if oldserver.Status != s.Status {

	switch s.Status {
	case 1:
		s.Start()

	case 2:
		go s.Stop()
	}
	// }

	//initServers()

	return nil

}

func deleteServer(s *Server) error {
	if existing := GetServer(s.ID); existing != nil {
		existing.Stop()
	} else if s.OwerCallsign != "" {
		s.Stop()
	}

	_, err := db.Exec(`delete from servers  where id=?`, s.ID)
	if err != nil {
		log.Println("delete server failed, ", err)
		return err
	}

	return nil

}
