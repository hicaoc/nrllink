package main

import (
	"context"
	"log"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	// 安全：不引入 net/http/pprof，避免 /debug/pprof 未授权暴露在业务端口
	//（内存 profile 可直接读出 JWT 密钥等敏感数据）

	"github.com/ipipdotnet/ipdb-go"
	"github.com/json-iterator/go/extra"
)

var dbip *ipdb.City

// safeGo 统一启动带 panic 恢复的后台协程，避免单点异常导致整个进程崩溃。
func safeGo(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("background goroutine %s panic recovered: %v\n%s", name, r, debug.Stack())
			}
		}()
		fn()
	}()
}

func main() {

	extra.RegisterFuzzyDecoders()

	conf.init()

	initTokenKey()

	var err error

	dbip, err = ipdb.NewCity(conf.System.IPfile)
	if err != nil {
		log.Fatal(err)
	}

	setQTH("MEETLY-201", "会议模式", qth{"会议模式", "MEETLY-201", time.Now(), "多人同时讲话"})

	db = getDB()

	updatedb()

	chatgptInit()

	initAllUserList()

	initPublicGroup()

	initAllDevList()

	// 先初始化日志队列再启动后台任务，避免早期语音包丢日志或启动竞态
	logbuffer = make(chan callLogEntry, 1000)
	logDone := make(chan struct{})
	safeGo("saveLog", func() {
		defer close(logDone)
		saveLog()
	})

	safeGo("callWSHub", callWSHub.run)
	safeGo("cronGetWxToken", cronGetWxToken)
	safeGo("checkdeviceOnline", checkdeviceOnline)
	safeGo("aprs", func() { NewAPRS().OnLoad() })
	safeGo("platformServerSync", startPlatformServerSync)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 在启动 HTTP 前准备好 UDP 监听，并在收到退出信号时优雅关闭 HTTP/UDP/队列/DB
	udpReady := make(chan struct{})
	udpDone := make(chan struct{})
	safeGo("udpServer", func() {
		defer close(udpDone)
		udpServerWithReady(udpReady)
	})
	select {
	case <-udpReady:
	case <-time.After(3 * time.Second):
	}

	safeGo("httpServer", jsonhttp.init)

	<-ctx.Done()
	log.Println("收到退出信号，开始优雅关闭服务...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdownHTTPServer(shutdownCtx)
	closeGlobalUDPConn()

	select {
	case <-udpDone:
	case <-time.After(2 * time.Second):
	}

	flushDeviceGroupPersist(2 * time.Second)
	close(logbuffer)
	select {
	case <-logDone:
	case <-time.After(2 * time.Second):
	}

	if db != nil {
		_ = db.Close()
	}
	log.Println("服务已优雅退出")

}
