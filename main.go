// SRT Bridge: receives SRT streams as a listener and hands them out again as
// a listener, all on one UDP port. The stream ID says which place a device
// talks to; a matrix decides what goes out on "<id>*forward".
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const version = "1.0.17"

func main() {
	headless := flag.Bool("headless", false, "run without the window (the interface stays reachable in a browser)")
	defCfg, defLog := dataPaths()
	cfgPath := flag.String("config", defCfg, "configuration file")
	logPath := flag.String("log", defLog, "log file; \"-\" writes to the console")
	flag.Parse()
	configFile, logName = *cfgPath, *logPath
	if abs, err := filepath.Abs(configFile); err == nil {
		configFile = abs
	}
	if abs, err := filepath.Abs(logName); err == nil && logName != "-" {
		logName = abs
	}

	if *logPath != "-" {
		// size, repeats and age of the log stay within limits, also over weeks (logfile.go)
		if lf, err := openLogFile(*logPath); err == nil {
			log.SetOutput(lf)
		}
	}
	log.Printf("SRT Bridge %s starting", version)
	noPowerThrottling()
	keepAwake()

	cfg, err := loadConfig(configFile)
	if err != nil {
		fatal("The configuration could not be read:\n" + err.Error())
	}

	webLn, err := listenWeb(cfg.WebAddr)
	if err != nil {
		fatal(fmt.Sprintf("The interface could not be opened on %s.\nIs SRT Bridge running already?\n\n%v", cfg.WebAddr, err))
	}

	hub := newHub(cfg, configFile) // the whole path: a file window of Windows changes the working folder
	if cfg.restored != "" {
		hub.note("%s", cfg.restored)
	}
	hub.start()
	go hub.statsLoop()
	go watchSystem()
	// Remote access: the certificate sits next to config.json.
	remote := newRemote(hub, filepath.Dir(configFile))
	output := newOutput(hub)
	whip := newWhip(hub)
	web := newWebServer(hub, remote, output, whip)
	remote.inner = web
	remote.sync()
	go remote.loop()
	go func() {
		if err := http.Serve(webLn, localOnly(web)); err != nil {
			log.Printf("web server stopped: %v", err)
		}
	}()
	// Bridge Output reads the bridge, so it is looked after once the interface answers.
	go output.loop()
	go whip.loop()

	url := "http://" + webLn.Addr().String() + "/"
	log.Printf("interface on %s", url)
	reopen.start(filepath.Dir(configFile))
	updates.start(filepath.Dir(configFile), "bridge", hub.connCount)
	if *headless {
		select {}
	}
	runWindow(url, hub)
	whip.shutdown()
	output.shutdown()
	remote.stop()
	hub.stop()
	time.Sleep(200 * time.Millisecond) // let the goodbye packets leave
	srtCleanup()                       // libsrt's threads must not run into the process exit
	log.Print("window closed, SRT Bridge ends")
}

func fatal(msg string) {
	log.Print(msg)
	showError(msg)
	os.Exit(1)
}
