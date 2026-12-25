package main

import (
	"bytes"
	"net"
	"net/netip"
	"runtime"
	"testing"
	"time"
)

func TestUDPMultiIPReplyAndForwarding(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("loopback 127.0.0.2 multi-IP socket test is linux-specific")
	}

	for _, network := range []string{"udp", "udp4"} {
		t.Run(network, func(t *testing.T) {
			serverConn, err := net.ListenUDP(network, &net.UDPAddr{IP: net.IPv4zero, Port: 0})
			if err != nil {
				t.Fatal(err)
			}
			defer serverConn.Close()
			enableUDPPktInfo(serverConn)

			serverPort := serverConn.LocalAddr().(*net.UDPAddr).Port
			serverAddr1 := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: serverPort}
			serverAddr2 := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: serverPort}

			client1Conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
			if err != nil {
				t.Fatal(err)
			}
			defer client1Conn.Close()

			client2Conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
			if err != nil {
				t.Fatal(err)
			}
			defer client2Conn.Close()

			gp := &group{
				ID:       1002,
				Name:     "multi-ip-test",
				Type:     0,
				connPool: &currentConnPool{devConnMap: make(map[string]*deviceInfo)},
			}

			dev1 := &deviceInfo{CallSign: "BG1IP1", SSID: 1, DevModel: 101, GroupID: gp.ID, ISOnline: true, Priority: 100}
			dev2 := &deviceInfo{CallSign: "BG1IP2", SSID: 2, DevModel: 101, GroupID: gp.ID, ISOnline: true, Priority: 100}

			// 1. Client2 sends heartbeat to 127.0.0.2; reply must come back from 127.0.0.2 (not 127.0.0.1).
			hb2 := encodeNRL21(dev2.CallSign, dev2.SSID, 2, dev2.DevModel, 0, nil)
			if _, err := client2Conn.WriteToUDP(hb2, serverAddr2); err != nil {
				t.Fatalf("client2 send heartbeat to %v failed: %v", serverAddr2, err)
			}

			buf := make([]byte, 2048)
			oob := make([]byte, udpPktInfoOOBSize)
			_ = serverConn.SetReadDeadline(time.Now().Add(time.Second))
			n, remote2, localIP2, err := readUDPPacket(serverConn, buf, oob)
			if err != nil {
				t.Fatalf("server read heartbeat2 failed: %v", err)
			}
			if localIP2 != netip.MustParseAddr("127.0.0.2") {
				t.Fatalf("localIP2 = %v, want 127.0.0.2", localIP2)
			}
			nrl2, err := newNRL21packet(remote2, buf[:n])
			if err != nil {
				t.Fatalf("decode heartbeat2 failed: %v", err)
			}
			nrl2.LocalIP = localIP2
			NRL21parser(nrl2, buf[:n], dev2, serverConn, gp)

			replyBuf := make([]byte, 2048)
			_ = client2Conn.SetReadDeadline(time.Now().Add(time.Second))
			rn, replyFrom, err := client2Conn.ReadFromUDP(replyBuf)
			if err != nil {
				t.Fatalf("client2 did not receive heartbeat reply: %v", err)
			}
			if !replyFrom.IP.Equal(net.IPv4(127, 0, 0, 2)) {
				t.Fatalf("client2 heartbeat reply src IP = %v, want 127.0.0.2", replyFrom.IP)
			}
			if !bytes.Equal(replyBuf[:rn], hb2) {
				t.Fatal("client2 heartbeat reply payload mismatch")
			}

			// 2. Client1 sends heartbeat to 127.0.0.1; reply must come back from 127.0.0.1.
			hb1 := encodeNRL21(dev1.CallSign, dev1.SSID, 2, dev1.DevModel, 0, nil)
			if _, err := client1Conn.WriteToUDP(hb1, serverAddr1); err != nil {
				t.Fatalf("client1 send heartbeat to %v failed: %v", serverAddr1, err)
			}
			_ = serverConn.SetReadDeadline(time.Now().Add(time.Second))
			n, remote1, localIP1, err := readUDPPacket(serverConn, buf, oob)
			if err != nil {
				t.Fatalf("server read heartbeat1 failed: %v", err)
			}
			if localIP1 != netip.MustParseAddr("127.0.0.1") {
				t.Fatalf("localIP1 = %v, want 127.0.0.1", localIP1)
			}
			nrl1, err := newNRL21packet(remote1, buf[:n])
			if err != nil {
				t.Fatalf("decode heartbeat1 failed: %v", err)
			}
			nrl1.LocalIP = localIP1
			NRL21parser(nrl1, buf[:n], dev1, serverConn, gp)

			_ = client1Conn.SetReadDeadline(time.Now().Add(time.Second))
			_, replyFrom1, err := client1Conn.ReadFromUDP(replyBuf)
			if err != nil {
				t.Fatalf("client1 did not receive heartbeat reply: %v", err)
			}
			if !replyFrom1.IP.Equal(net.IPv4(127, 0, 0, 1)) {
				t.Fatalf("client1 heartbeat reply src IP = %v, want 127.0.0.1", replyFrom1.IP)
			}

			// 3. Client1 (on 127.0.0.1) sends voice -> Server forwards to Client2 using 127.0.0.2!
			voice1 := encodeNRL21(dev1.CallSign, dev1.SSID, 1, dev1.DevModel, 0, bytes.Repeat([]byte{0xd5}, 160))
			if _, err := client1Conn.WriteToUDP(voice1, serverAddr1); err != nil {
				t.Fatal(err)
			}
			_ = serverConn.SetReadDeadline(time.Now().Add(time.Second))
			n, remoteV1, localIPV1, err := readUDPPacket(serverConn, buf, oob)
			if err != nil {
				t.Fatal(err)
			}
			nrlV1, err := newNRL21packet(remoteV1, buf[:n])
			if err != nil {
				t.Fatal(err)
			}
			nrlV1.LocalIP = localIPV1
			forwardVoice(nrlV1, dev1, buf[:n], serverConn, gp)

			_ = client2Conn.SetReadDeadline(time.Now().Add(time.Second))
			vn, voiceFrom, err := client2Conn.ReadFromUDP(replyBuf)
			if err != nil {
				t.Fatalf("client2 did not receive forwarded voice: %v", err)
			}
			if !voiceFrom.IP.Equal(net.IPv4(127, 0, 0, 2)) {
				t.Fatalf("forwarded voice to client2 src IP = %v, want 127.0.0.2", voiceFrom.IP)
			}
			if !bytes.Equal(replyBuf[:vn], voice1) {
				t.Fatal("forwarded voice payload mismatch")
			}

			// 4. Client2 switches target server IP from 127.0.0.2 to 127.0.0.1 with the same client port.
			if _, err := client2Conn.WriteToUDP(hb2, serverAddr1); err != nil {
				t.Fatal(err)
			}
			_ = serverConn.SetReadDeadline(time.Now().Add(time.Second))
			n, remote2New, localIP2New, err := readUDPPacket(serverConn, buf, oob)
			if err != nil {
				t.Fatal(err)
			}
			nrl2New, err := newNRL21packet(remote2New, buf[:n])
			if err != nil {
				t.Fatal(err)
			}
			nrl2New.LocalIP = localIP2New
			NRL21parser(nrl2New, buf[:n], dev2, serverConn, gp)

			_, _, storedLocalIP, _ := dev2.getUDPEndpoint()
			if storedLocalIP != netip.MustParseAddr("127.0.0.1") {
				t.Fatalf("dev2 updated localIP = %v, want 127.0.0.1", storedLocalIP)
			}
			_ = client2Conn.SetReadDeadline(time.Now().Add(time.Second))
			_, replyFrom2New, err := client2Conn.ReadFromUDP(replyBuf)
			if err != nil {
				t.Fatal(err)
			}
			if !replyFrom2New.IP.Equal(net.IPv4(127, 0, 0, 1)) {
				t.Fatalf("client2 switched heartbeat reply src IP = %v, want 127.0.0.1", replyFrom2New.IP)
			}
		})
	}
}

func TestWriteUDPPacketFallsBackWhenLocalIPUnavailable(t *testing.T) {
	serverConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer serverConn.Close()

	peerConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer peerConn.Close()

	// 192.0.2.99 (TEST-NET-1) is not assigned locally; writeUDPPacket must gracefully fall back.
	bogusLocal := netip.MustParseAddr("192.0.2.99")
	payload := []byte("hello-fallback")
	if _, err := writeUDPPacket(serverConn, payload, peerConn.LocalAddr().(*net.UDPAddr), bogusLocal); err != nil {
		t.Fatalf("writeUDPPacket fallback failed: %v", err)
	}

	buf := make([]byte, 64)
	_ = peerConn.SetReadDeadline(time.Now().Add(time.Second))
	n, _, err := peerConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("peer did not receive fallback packet: %v", err)
	}
	if !bytes.Equal(buf[:n], payload) {
		t.Fatalf("payload = %q, want %q", buf[:n], payload)
	}
}
