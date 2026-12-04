// helper is a test program for run_command. Modes:
//
//	args                 print os.Args[1:] as JSON
//	stdin                print what was read from stdin
//	gbk                  print GBK-encoded Chinese
//	ansi                 print colored output and a \r progress bar
//	lines N              print N numbered lines
//	sleep N [pidfile]    spawn a child "sleep" that writes its pid, then sleep N seconds
//	child N pidfile      write own pid to pidfile, sleep N seconds
//	orphan pidfile       spawn a long-sleeping child and exit immediately
//	exit N               exit with code N after writing to stderr
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "args":
		b, _ := json.Marshal(os.Args[2:])
		fmt.Println(string(b))
	case "stdin":
		b, _ := io.ReadAll(os.Stdin)
		fmt.Printf("stdin=%q\n", string(b))
	case "gbk":
		// "中文输出" in GBK
		os.Stdout.Write([]byte{0xD6, 0xD0, 0xCE, 0xC4, 0xCA, 0xE4, 0xB3, 0xF6, '\r', '\n'})
	case "ansi":
		fmt.Print("\x1b[31mred\x1b[0m text\n")
		fmt.Print("progress 10%\rprogress 50%\rprogress 100%\n")
	case "lines":
		n, _ := strconv.Atoi(os.Args[2])
		for i := 1; i <= n; i++ {
			fmt.Printf("line %d\n", i)
		}
	case "sleep":
		n, _ := strconv.Atoi(os.Args[2])
		if len(os.Args) > 3 {
			c := exec.Command(os.Args[0], "child", strconv.Itoa(n), os.Args[3])
			_ = c.Start()
		}
		fmt.Println("sleeping")
		time.Sleep(time.Duration(n) * time.Second)
	case "child":
		n, _ := strconv.Atoi(os.Args[2])
		_ = os.WriteFile(os.Args[3], []byte(strconv.Itoa(os.Getpid())), 0o644)
		time.Sleep(time.Duration(n) * time.Second)
	case "orphan":
		c := exec.Command(os.Args[0], "child", "60", os.Args[2])
		_ = c.Start()
		for i := 0; i < 50; i++ { // wait until the child wrote its pid
			if _, err := os.Stat(os.Args[2]); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		fmt.Println("parent done")
	case "serve":
		time.Sleep(700 * time.Millisecond)
		ln, err := net.Listen("tcp", "127.0.0.1:"+os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, "listen failed:", err)
			os.Exit(1)
		}
		fmt.Println("server ready on port", os.Args[2])
		go func() {
			for i := 1; ; i++ {
				time.Sleep(100 * time.Millisecond)
				fmt.Printf("tick %d\n", i)
			}
		}()
		for {
			c, err := ln.Accept()
			if err == nil {
				c.Close()
			}
		}
	case "exit":
		n, _ := strconv.Atoi(os.Args[2])
		fmt.Fprintln(os.Stderr, "something failed")
		os.Exit(n)
	}
}
