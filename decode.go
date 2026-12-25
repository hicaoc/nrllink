package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"time"
)

var ssidStrTable [256]string

func init() {
	for i := range ssidStrTable {
		ssidStrTable[i] = strconv.Itoa(i)
	}
}

type NRL21packet struct {
	timeStamp  time.Time
	UDPAddrStr string
	UDPAddr    *net.UDPAddr //报文来源UDP地址和端口
	LocalIP    netip.Addr   //报文到达服务器的本机目标IP（多IP服务器原路回复用）
	Version    string       //协议标识 “NRL2” 每个报文都以 NRL2 4个字节开头
	Length     uint16       //上层数据长度
	DMRID      uint32       //设备唯一标识 长度3字节
	Password   string       //密码11个字节
	Type       byte         //上层数据类型 一个字节 0:保留， 1：G.711语音，2：心跳  3：设备配置 4：保留，5. 文本消息，6，设备控制设备， 7，设备要求加入组等指令 9:服务器互联语音,11 AT透传
	Status     byte         //设备状态位
	Count      uint16       //报文计数器2节
	CallSign   string       //所有者呼号 6字节
	SSID       byte         //所有者呼号 1字节
	DevModel   byte         //设备型号

	OriginalCallsign string //原始呼号
	OriginalSSID     uint8  //原始SSID
	OriginalIP       net.IP //原始IP

	DATA []byte //上层数据内容

	// webPCM is 8 kHz mono PCM for browser monitoring and mixing.
	// The original DATA remains untouched for NRL forwarding.
	webPCM        []int16
	webPCMDecoded bool
	webPCMErr     error
	legacyG711    []byte
}

func newNRL21packet(remoteaddr *net.UDPAddr, d []byte) (packet *NRL21packet, err error) {
	packet = &NRL21packet{}

	err = packet.decodeNRL21(d)

	if err != nil {
		return nil, err
	}

	packet.UDPAddr = remoteaddr
	packet.UDPAddrStr = remoteaddr.String()
	packet.timeStamp = time.Now()
	return
}

/*
NRL2 协议规范 (NRL2 Protocol Specification)

报文头部固定长度为 48 字节，大端序 (BigEndian)。

偏移 (Offset) | 长度 (Length) | 字段名 (Field)      | 说明 (Description)
--------------|---------------|---------------------|---------------------------------------------------
0-3           | 4             | Version             | 协议标识，固定为 ASCII "NRL2"
4-5           | 2             | Length              | 报文总长度 (头部+数据)，uint16
6-8           | 3             | DMRID               | 设备DMR标识。decode 取 3 字节 [6:9]
9-19          | 11            | Password            | 设备访问密码
20            | 1             | Type                | 数据类型：
              |               |                     | 0: 保留
              |               |                     | 1: G.711 语音 (PCM A-law)
              |               |                     | 2: 心跳 (Heartbeat) 2秒一次
              |               |                     | 3: 设备配置 (Config)
              |               |                     | 5: 文本消息 (Text Message)
              |               |                     | 6: 设备控制 (Control)
              |               |                     | 7: 组加入指令 (Join Group)
			  |			      |                     | 8: Opus 16K
              |               |                     | 9: 服务器互联语音 (Server Interconnect Voice) //后续版本废弃
              |               |                     | 11: AT 透传 (AT Passthrough)
21            | 1             | Status              | 设备状态位 //下个版本去掉，变成保留字段
22-23         | 2             | Count               | 报文计数器
24-29         | 6             | CallSign            | 所有者呼号，不足 6 位补 0
30            | 1             | SSID                | 所有者 SSID  0保留，1-99硬件， 100-199软件，200-255 服务器特殊用途
31            | 1             | DevModel            | 设备型号    0保留 1-99硬件， 100-199软件，200-255 服务器特殊用途
32-45         | 16            | Reserved/Extended   | 保留项或扩展内容
46-47         | 2             | CRC                 | 校验码
48-           | -             | DATA                | 上层协议数据负载


//扩展内容 设备型号是200或者255，或者 Type 是 9 的报文，扩展内容定义如下：（9之后版本废弃）
32-37         | 6             | OrigCallsign        | 原始呼号 (仅 dev200,255 使用；其余类型作为扩展内容)
38            | 1             | OrigSSID            | 原始 SSID (仅 dev200,255 使用；其余类型作为扩展内容)
39-42         | 4             | OrigIP              | 原始 IP 地址 (仅 dev200,255使用；其余类型作为扩展内容)


//type 5 文本消息子类型规范，使用[]头表达内容的媒体类型,不带方括号的默认为纯文本类型，
/*
[text]text/plain  纯文本消息
[loc]application/location  位置消息，经纬度
[json]application/json  json消息
[xml]application/xml  xml消息
[html]text/html  html消息

//下面几种体积大的类型，须通过oss上传，NRL报文只传输媒体在oss上的链接
[bin]application/octet-stream url
[img]image/jpeg url
[video]video/mp4 url
[audio]audio/mp3 url

*/
//type 1 G.711 语音编码格式 PCM A-law
/*
Sample rate: 8kHz
Channels: 1
Frame size: 20ms (160 samples @8k) 之前500字节的下个版本废弃
Bitrate: 64 kbps
*/

//type 8 语音编码格式 opus
/*
Sample rate: 16kHz
Channels: 1
Frame size: 20ms (320 samples @16k)
Bitrate: 32–40 kbps (Default VBR)
Application: OPUS_APPLICATION_VOIP
Complexity: 10
*/

const nrlCallsignTrimCutset = "\x00\r\n "

func (n *NRL21packet) decodeNRL21(d []byte) (err error) {

	if len(d) < 48 {
		return errors.New("packet too short ")
	}
	if d[0] != 'N' || d[1] != 'R' || d[2] != 'L' || d[3] != '2' {
		return errors.New("not NRL packet ")
	}
	n.Version = "NRL2"

	n.Length = binary.BigEndian.Uint16(d[4:6])

	n.DMRID = bytesToUint24(d[6:9])
	n.Type = d[20]
	n.Status = d[21]
	n.Count = binary.BigEndian.Uint16(d[22:24])
	n.CallSign = string(bytes.TrimRight(d[24:30], nrlCallsignTrimCutset))

	if n.CallSign == "" || !IsCallSign(n.CallSign) {
		return errors.New("callsign error")
	}

	n.SSID = d[30]
	n.DevModel = d[31]

	if n.Type == 9 || n.DevModel == 200 || n.DevModel == 255 || n.SSID == 200 || n.SSID == 255 {
		n.OriginalCallsign = string(bytes.TrimRight(d[32:38], nrlCallsignTrimCutset))
		n.OriginalSSID = d[38]
		n.OriginalIP = d[39:43]
	}

	n.DATA = d[48:]

	return nil

}

func (n *NRL21packet) String() string {
	return fmt.Sprintf("ver:%v len:%v DMIID:%v CallSign:%v-%v type:%v len:%v  Count:%v  %02X ", n.Version, n.Length, n.DMRID, n.CallSign, n.SSID, n.Type, len(n.DATA), n.Count, n.DATA)
}

type G711Voice struct {
	Number uint32
	DATA   []byte
}

// func calculateCpuId(callSign string) []byte {
// 	// 将字符串生成 32 位哈希值
// 	var hash uint32 = 0
// 	for _, char := range callSign {
// 		hash = (hash*31 + uint32(char))
// 	}

// 	cpuIdBytes := make([]byte, 4)
// 	binary.BigEndian.PutUint32(cpuIdBytes[:4], hash)

// 	return cpuIdBytes

// 	// 将哈希值转换为 7 字节的十六进制字符串

// }
var zero6 = make([]byte, 9)

func NRL21SetCallsignSSID(callsign string, ssid byte, packet []byte) []byte {
	copy(packet[24:30], zero6)
	copy(packet[24:30], callsign)

	packet[30] = ssid

	return packet

}

func bytesToUint24(b []byte) uint32 {
	if len(b) < 3 {
		return 0
	}
	return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
}

func NRL21SetDevDMRID(dmrid uint32, packet []byte) {

	packet[6] = byte(dmrid >> 16)
	packet[7] = byte(dmrid >> 8)
	packet[8] = byte(dmrid)

}

func NRL21replace200and255dev(callsign string, ssid, packetType, DevModel uint8, originalCallsign string, originaSSID uint8, originalIP net.IP, dmrid uint32, data []byte) (packet []byte) {
	if len(data) < 48 {
		return append([]byte(nil), data...)
	}

	packet = make([]byte, len(data))

	copy(packet, data)

	// 写入 DMRID

	NRL21SetDevDMRID(dmrid, packet)

	// 写入 Type  2
	packet[20] = packetType

	// 写入 CallSign（先清零全部 6 字节，避免 3~5 位呼号残留旧尾字节）
	clear(packet[24:30])
	copy(packet[24:30], callsign)

	// 写入 SSID
	packet[30] = ssid

	// 写入 DevMode
	packet[31] = DevModel

	// 协议原始呼号（先清零全部 6 字节）
	clear(packet[32:38])
	copy(packet[32:38], originalCallsign)

	// 写入原始SSID
	packet[38] = originaSSID

	// 写入 IP 地址（先清零 4 字节，避免 IPv6 或 nil IP 残留旧字节）
	clear(packet[39:43])
	copy(packet[39:43], originalIP)

	return packet

}

func encodeNRL21(callsign string, ssid, packetType, DevModel uint8, dmrid uint32, data []byte) (packet []byte) {

	//编码报名

	const fixedBufferSize = 48

	// 计算总大小
	totalSize := fixedBufferSize + len(data)

	// 创建字节切片
	packet = make([]byte, totalSize)

	// 写入固定头部
	copy(packet[0:4], []byte("NRL2"))

	// 写入长度
	binary.BigEndian.PutUint16(packet[4:6], uint16(totalSize))

	// 写入 DMRID

	NRL21SetDevDMRID(dmrid, packet)

	// 写入 Type  2
	packet[20] = packetType

	// 写入 Status
	packet[21] = 1

	// 写入 Count
	// binary.BigEndian.PutUint16(data[18:20], n.Count)

	// 写入 CallSign
	copy(packet[24:30], callsign)
	// if len(callsign) == 5 {
	// 	packet[29] = 0
	// }

	// 写入 SSID
	packet[30] = ssid

	// 写入 DevMode
	packet[31] = DevModel

	// 写入 DATA
	if len(data) > 0 {
		copy(packet[48:], data)
	}

	return packet

}

func getCallsignSSID(callsign string, ssid byte) string {
	return callsign + "-" + ssidStrTable[ssid]
}

// type COMData struct {
// 	Number int32
// 	DATA   []byte
// }

// type controlData struct {
// 	DeviceID    string
// 	SubDeviceID string
// 	Value       int
// }
