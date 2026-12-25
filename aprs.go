package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type Aprs struct {
	mu        sync.Mutex
	Status    string
	Timer     *time.Ticker
	tcpClient *TCPClient
	errorChan chan error
	stopWatch chan struct{}
}

func (a *Aprs) setStatus(status string) {
	a.mu.Lock()
	a.Status = status
	a.mu.Unlock()
}

func (a *Aprs) notifyErr(err error) {
	if err == nil || a.errorChan == nil {
		return
	}
	select {
	case a.errorChan <- err:
	default:
	}
}

func NewAPRS() *Aprs {
	return &Aprs{}
}

func (a *Aprs) OnLoad() {
	if conf.APRS.APRSServerHost == "" || conf.APRS.APRSServerPort == "" || conf.APRS.Longitude == 0 || conf.APRS.CallSign == "" {
		fmt.Println("APRS:arps启动失败，请检查APRS配置")
		return
	}

	a.errorChan = make(chan error, 1)

	for {
		a.errorChan = make(chan error, 1)
		a.tcpClient = NewTCPClient(conf.APRS.APRSServerHost, conf.APRS.APRSServerPort, a.handleTcpMessage)
		a.tcpClient.onError = a.notifyErr
		a.tcpClient.Connect()

		if err := a.Login(); err != nil {
			a.tcpClient.Close()
			fmt.Printf("APRS 登录失败，重新建立连接: %v\n", err)
			time.Sleep(time.Second * 5)
			continue
		}

		time.Sleep(time.Second * 5)

		// 启动位置上报协程（每次重连前确保旧 ticker 已停止）
		a.startLocationWatch()

		err := <-a.errorChan

		a.stopLocationWatch()
		a.tcpClient.Close()

		time.Sleep(time.Second * 5)
		fmt.Printf("APRS 发送错误，重新初始化TCP连接: %v\n", err)

	}

}

func (a *Aprs) stopLocationWatch() {
	a.mu.Lock()
	if a.Timer != nil {
		a.Timer.Stop()
		a.Timer = nil
	}
	if a.stopWatch != nil {
		close(a.stopWatch)
		a.stopWatch = nil
	}
	a.mu.Unlock()
}

func (a *Aprs) OnUnload() {
	a.stopLocationWatch()
	if a.tcpClient != nil {
		a.tcpClient.Close()
	}
}

func (a *Aprs) startLocationWatch() {
	a.stopLocationWatch()

	ticker := time.NewTicker(10 * time.Minute)
	stop := make(chan struct{})
	a.mu.Lock()
	a.Timer = ticker
	a.stopWatch = stop
	a.mu.Unlock()

	go func() {
		defer ticker.Stop()

		if err := a.sendAprsPosition(); err != nil {
			a.notifyErr(fmt.Errorf("发送APRS位置失败: %v", err))
			return
		}

		wait := func(d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-stop:
				return false
			case <-t.C:
				return true
			}
		}

		if !wait(time.Minute) {
			return
		}
		if err := a.sendAprsPosition(); err != nil {
			a.notifyErr(fmt.Errorf("发送APRS位置失败: %v", err))
			return
		}
		if !wait(5 * time.Minute) {
			return
		}
		if err := a.sendAprsPosition(); err != nil {
			a.notifyErr(fmt.Errorf("发送APRS位置失败: %v", err))
			return
		}

		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := a.sendAprsPosition(); err != nil {
					a.notifyErr(fmt.Errorf("发送APRS位置失败: %v", err))
					fmt.Printf("发送APRS位置失败: %v\n", err)
					return
				}
			}
		}
	}()

}

func (a *Aprs) Login() error {

	//认证
	passcode := conf.APRS.Passcode

	if conf.APRS.Passcode == 0 {
		passcode = GenerateAPRSPasscode(conf.APRS.CallSign)
	}

	err := a.tcpClient.Send(fmt.Sprintf("user %s pass %d vers NRL 1.0\n", conf.APRS.CallSign, passcode))
	if err != nil {
		fmt.Printf("APRS:认证失败: %v\n", err)
		return err
	}
	fmt.Println("APRS:认证成功")
	return nil

}

func (a *Aprs) sendAprsPosition() error {

	// 构造APRS数据包
	aprsPacket := a.formatAprsPacket(conf.APRS.CallSign, conf.APRS.SSID, conf.APRS.SelfAddress, conf.APRS.SelfPort,
		conf.APRS.Longitude, conf.APRS.Latitude, conf.APRS.Altitude)

	// 发送数据
	err := a.tcpClient.Send(aprsPacket)

	if err != nil {
		fmt.Printf("APRS:发送APRS位置失败: %v\n", err)
		a.setStatus("发送失败")
		return err
	}
	a.setStatus("位置已发送")

	aprsPacket2 := a.formatAprsPackettwo(conf.SystemInfo.PlatformName, conf.APRS.CallSign, conf.APRS.SSID,
		getOnlineDevNumberStat(), countDevCallsignSSID())

	err = a.tcpClient.Send(aprsPacket2)

	if err != nil {
		fmt.Printf("APRS:发送附加信息失败: %v\n", err)
		a.setStatus("发送失败")
		return err
	}
	a.setStatus("位置已发送")
	return nil

}

func (a *Aprs) formatAprsPacket(callSign, ssid, address, port string, lat, lon float64, altitude string) string {
	latStr := a.decToAprs(lat, true)
	lonStr := a.decToAprs(lon, false)

	// return fmt.Sprintf("%s-%s>NRLSRV,TCPIP*:!%s/%sI000/000/A=%s @udp://%s:%s,NRL互联服务器\n",
	// 	callSign, ssid, latStr, lonStr, altitude, address, port)

	return fmt.Sprintf("%s-%s>NRLSRV,TCPIP*:!%s/%sI @udp://%s:%s,NRL互联服务器\n",
		callSign, ssid, latStr, lonStr, address, port)
}

func (a *Aprs) formatAprsPackettwo(name, callSign, ssid string, onlineNumber, total int) string {

	return fmt.Sprintf("%s-%s>NRLSRV,TCPIP*:>在线:%d,高峰:%d,%s\n",
		callSign, ssid, onlineNumber, total, name)
}

func (a *Aprs) handleTcpMessage(message []byte) {
	a.setStatus("收到服务器响应")

	// 2秒后清除状态
	time.AfterFunc(2*time.Second, func() {
		a.setStatus("")
	})
}

func (a *Aprs) decToAprs(dec float64, isLat bool) string {
	dir := ""
	if dec >= 0 {
		if isLat {
			dir = "N"
		} else {
			dir = "E"
		}
	} else {
		if isLat {
			dir = "S"
		} else {
			dir = "W"
		}
	}

	dec = abs(dec)
	deg := int(dec)
	min := (dec - float64(deg)) * 60

	if isLat {
		return fmt.Sprintf("%02d%05.2f%s", deg, min, dir)
	}
	return fmt.Sprintf("%03d%05.2f%s", deg, min, dir)
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func GenerateAPRSPasscode(callsign string) int {
	parts := strings.Split(callsign, "-")
	callsign = strings.ToUpper(parts[0])

	passcode := 29666
	i := 0
	for i < len(callsign) {
		passcode ^= int(callsign[i]) * 256
		if i+1 < len(callsign) {
			passcode ^= int(callsign[i+1])
		}
		i += 2
	}
	passcode &= 32767
	return passcode
}
