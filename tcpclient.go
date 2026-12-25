package main

import (
	"bufio"
	"errors"
	"log"
	"net"
	"sync"
	"time"
)

func NewTCPClient(host, port string, onMessage func(message []byte)) *TCPClient {
	return &TCPClient{
		host:      host,
		port:      port,
		onMessage: onMessage,
	}
}

type TCPClient struct {
	mu        sync.Mutex
	host      string
	port      string
	conn      net.Conn
	onMessage func(message []byte)
	onError   func(err error)
}

func (c *TCPClient) Connect() {

	for {

		conn, err := net.DialTimeout("tcp", net.JoinHostPort(c.host, c.port), 10*time.Second)
		if err != nil {
			log.Println("无法连接到TCP服务器:", err)
			time.Sleep(5 * time.Second)
			continue
		}
		c.mu.Lock()
		c.conn = conn
		c.mu.Unlock()
		log.Println("已连接到TCP服务器")
		go c.readMessages(conn)
		return

	}

}

func (c *TCPClient) Send(message string) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errors.New("tcp connection not established")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := conn.Write([]byte(message))
	return err
}

func (c *TCPClient) Close() error {
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}

func (c *TCPClient) readMessages(conn net.Conn) error {
	reader := bufio.NewReader(conn)
	for {
		message, err := reader.ReadBytes('\n')
		if err != nil {
			log.Printf("读取TCP消息错误: %v\n", err)
			if c.onError != nil {
				c.onError(err)
			}
			return err
		}
		if c.onMessage != nil {
			c.onMessage(message)
		}
	}
}
