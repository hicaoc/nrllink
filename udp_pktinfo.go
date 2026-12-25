package main

import (
	"errors"
	"log"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const (
	udpPktInfoOOBSize      = 128
	udpPktInfoCacheMaxSize = 256
)

var (
	pktInfoOOBCache      sync.Map // netip.Addr -> []byte
	pktInfoOOBCacheCount atomic.Int32
)

// enableUDPPktInfo 开启 UDP socket 的 IP_PKTINFO / IPV6_RECVPKTINFO，
// 使多 IP / 多网卡服务器上收包时能获取客户端请求到达的本机目标 IP，并在回包时指定相同源 IP。
func enableUDPPktInfo(conn *net.UDPConn) {
	if conn == nil {
		return
	}
	err4 := ipv4.NewPacketConn(conn).SetControlMessage(ipv4.FlagDst, true)
	err6 := ipv6.NewPacketConn(conn).SetControlMessage(ipv6.FlagDst, true)
	if err4 != nil && err6 != nil {
		log.Printf("udp enable pktinfo failed (ipv4=%v, ipv6=%v); fallback to default routing source IP", err4, err6)
	}
}

func normalizeLocalIP(ip net.IP) netip.Addr {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() {
		return netip.Addr{}
	}
	if addr.Is4() && addr == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return netip.Addr{}
	}
	return addr
}

func parseUDPLocalIP(oob []byte) netip.Addr {
	if len(oob) == 0 {
		return netip.Addr{}
	}
	var cm4 ipv4.ControlMessage
	if err := cm4.Parse(oob); err == nil && len(cm4.Dst) > 0 {
		if ip := normalizeLocalIP(cm4.Dst); ip.IsValid() {
			return ip
		}
	}
	var cm6 ipv6.ControlMessage
	if err := cm6.Parse(oob); err == nil && len(cm6.Dst) > 0 {
		if ip := normalizeLocalIP(cm6.Dst); ip.IsValid() {
			return ip
		}
	}
	return netip.Addr{}
}

func readUDPPacket(conn *net.UDPConn, data, oob []byte) (int, *net.UDPAddr, netip.Addr, error) {
	n, oobn, _, remoteaddr, err := conn.ReadMsgUDP(data, oob)
	if err != nil {
		return 0, nil, netip.Addr{}, err
	}
	return n, remoteaddr, parseUDPLocalIP(oob[:oobn]), nil
}

func marshalPktInfoOOB(localIP netip.Addr) []byte {
	if !localIP.IsValid() {
		return nil
	}
	localIP = localIP.Unmap()
	if localIP.Is4() {
		a4 := localIP.As4()
		return (&ipv4.ControlMessage{Src: net.IP(a4[:])}).Marshal()
	}
	if localIP.Is6() {
		a16 := localIP.As16()
		return (&ipv6.ControlMessage{Src: net.IP(a16[:])}).Marshal()
	}
	return nil
}

func pktInfoOOBForIP(localIP netip.Addr) []byte {
	if !localIP.IsValid() {
		return nil
	}
	localIP = localIP.Unmap()
	if v, ok := pktInfoOOBCache.Load(localIP); ok {
		return v.([]byte)
	}
	oob := marshalPktInfoOOB(localIP)
	if len(oob) == 0 {
		return nil
	}
	if pktInfoOOBCacheCount.Load() < udpPktInfoCacheMaxSize {
		if _, loaded := pktInfoOOBCache.LoadOrStore(localIP, oob); !loaded {
			pktInfoOOBCacheCount.Add(1)
		}
	}
	return oob
}

func writeUDPPacket(conn *net.UDPConn, packet []byte, dstAddr *net.UDPAddr, localIP netip.Addr) (int, error) {
	return writeUDPPacketWithOOB(conn, packet, dstAddr, localIP, nil)
}

func writeUDPPacketWithOOB(conn *net.UDPConn, packet []byte, dstAddr *net.UDPAddr, localIP netip.Addr, oob []byte) (int, error) {
	if conn == nil || dstAddr == nil {
		return 0, nil
	}
	if localIP.IsValid() {
		localIP = localIP.Unmap()
		dstIs4 := dstAddr.IP.To4() != nil
		if (localIP.Is4() && dstIs4) || (localIP.Is6() && !dstIs4) {
			if len(oob) == 0 {
				oob = pktInfoOOBForIP(localIP)
			}
			if len(oob) > 0 {
				n, _, err := conn.WriteMsgUDP(packet, oob, dstAddr)
				if err == nil {
					return n, nil
				}
				// 若本机 IP 在运行时被移除/变更或源地址路由不可达，平滑回退到默认路由发送
				if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.ENETUNREACH) {
					return conn.WriteToUDP(packet, dstAddr)
				}
				return n, err
			}
		}
	}
	return conn.WriteToUDP(packet, dstAddr)
}
