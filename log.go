package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

type callLogEntry struct {
	EndTime    time.Time
	CallSign   string
	SSID       byte
	DeviceID   int
	GroupID    int
	DurationMS int
}

func (e callLogEntry) String() string {
	return fmt.Sprintf("%v,%v-%v,%v,%v,%v", e.EndTime.Format("2006-01-02 15:04:05"), e.CallSign, e.SSID, e.DeviceID, e.GroupID, e.DurationMS/1000+1)
}

var (
	logbuffer     chan callLogEntry
	logDropCount  atomic.Uint64
)

// enqueueCallLog captures a value snapshot of the device's voice metadata and
// enqueues it without blocking the UDP receive loop.
func enqueueCallLogEntry(entry callLogEntry) {
	if logbuffer == nil {
		return
	}
	select {
	case logbuffer <- entry:
	default:
		if dropped := logDropCount.Add(1); dropped == 1 || dropped%1000 == 0 {
			log.Printf("call log buffer full, dropped=%d", dropped)
		}
	}
}

func enqueueCallLog(dev *deviceInfo) {
	if dev == nil || logbuffer == nil {
		return
	}
	dev.stateMu.RLock()
	entry := callLogEntry{
		EndTime:    dev.LastVoiceEndTime,
		CallSign:   dev.CallSign,
		SSID:       dev.SSID,
		DeviceID:   dev.ID,
		GroupID:    dev.GroupID,
		DurationMS: dev.LastVoiceDuration,
	}
	dev.stateMu.RUnlock()
	enqueueCallLogEntry(entry)
}

func saveLog() {

	timer := time.NewTimer(timeUntilNext10Minutes())
	defer timer.Stop()

	var file *os.File
	closeFile := func() {
		if file != nil {
			if err := file.Close(); err != nil {
				log.Println("关闭日志文件失败:", err)
			}
			file = nil
		}
	}
	defer closeFile()

	for {
		select {
		case logEntry, ok := <-logbuffer:
			if !ok {
				log.Println("日志缓存被关闭，停止写日志")
				return
			}
			if conf.System.CallLogPath != "" {
				if file == nil {
					file = createFile()
				}
				if file != nil {
					if _, err := file.WriteString(logEntry.String() + "\n"); err != nil {
						log.Println("写入日志文件失败:", err)
					}
				}
			}
		case <-timer.C:
			// 每10分钟轮换日志文件（延迟在下次写入时按需创建，避免空目录/空文件泛滥）
			closeFile()
			timer.Reset(timeUntilNext10Minutes())
		}
	}

}

func createFile() *os.File {
	if conf.System.CallLogPath == "" {
		return nil
	}

	parserDate := time.Now().Format("20060102")
	logDir := filepath.Join(conf.System.CallLogPath, parserDate)
	if err := os.MkdirAll(logDir, 0o750); err != nil {
		log.Println("创建日志目录失败:", err)
		return nil
	}

	fileName := filepath.Join(logDir, "calllog."+time.Now().Format("20060102150405")+".txt")
	file, err := os.OpenFile(fileName, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		log.Println("创建或打开日志文件失败:", err)
		return nil
	}

	log.Println("开始新的日志文件:", fileName)
	return file

}

func timeUntilNext10Minutes() time.Duration {
	now := time.Now()
	next := now.Truncate(time.Minute * 10).Add(time.Minute * 10)
	return time.Until(next)
}
