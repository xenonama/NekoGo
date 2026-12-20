//go:build windows

// nekogo-cli (feature 49): talks to the running NekoGo GUI over its
// authenticated local named pipe.
//
//	nekogo-cli connect <profile-id>
//	nekogo-cli disconnect
//	nekogo-cli status [--json]
//	nekogo-cli switch <profile-id>
//	nekogo-cli scan [profile-id]
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"nekogo/controlproto"
)

func configDir() (string, error) {
	if d := os.Getenv("APPDATA"); d != "" {
		return filepath.Join(d, "NekoGo"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "nekogo"), nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "nekogo-cli:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println("usage: nekogo-cli <connect|disconnect|status|switch|scan> [profile-id] [--json]")
		return nil
	}
	cmd := strings.ToLower(args[0])
	arg := ""
	asJSON := false
	for _, a := range args[1:] {
		if a == "--json" {
			asJSON = true
			continue
		}
		if strings.HasPrefix(a, "--") {
			return fmt.Errorf("unknown option %s", a)
		}
		if arg == "" {
			arg = a
		} else {
			return fmt.Errorf("unexpected argument %q", a)
		}
	}
	dir, err := configDir()
	if err != nil {
		return err
	}
	tokenBytes, err := os.ReadFile(filepath.Join(dir, controlproto.TokenFile))
	if err != nil {
		return fmt.Errorf("read control token (start NekoGo first): %w", err)
	}
	token := strings.TrimSpace(string(tokenBytes))
	name, err := controlproto.PipeName()
	if err != nil {
		return err
	}
	conn, err := controlproto.Dial(name, 3*time.Second)
	if err != nil {
		return fmt.Errorf("connect to running NekoGo: %w", err)
	}
	defer conn.Close()
	// Requests may take a while (connect); allow a generous read deadline.
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	req := controlproto.Request{Token: token, Cmd: cmd, Arg: arg, JSON: asJSON}
	raw, _ := json.Marshal(req)
	if _, err := conn.Write(append(raw, '\n')); err != nil {
		return err
	}
	line, err := bufio.NewReaderSize(conn, 1<<20).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return fmt.Errorf("read response: %w", err)
	}
	var resp controlproto.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Error)
	}
	if asJSON {
		fmt.Println(string(resp.Result))
		return nil
	}
	printResult(cmd, resp.Result)
	return nil
}

func printResult(cmd string, raw json.RawMessage) {
	if cmd == "status" || cmd == "connect" || cmd == "disconnect" || cmd == "switch" {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			running := fmt.Sprint(m["running"])
			fmt.Printf("connected: %s\n", running)
			if core, ok := m["core"]; ok && fmt.Sprint(core) != "" {
				fmt.Printf("core: %s\n", core)
			}
			if name, ok := m["activeProfileName"]; ok && fmt.Sprint(name) != "" {
				fmt.Printf("profile: %s (%v)\n", name, m["activeProfile"])
			} else if id, ok := m["profileId"]; ok && fmt.Sprint(id) != "" {
				fmt.Printf("profile: %v\n", id)
			}
			if errText, ok := m["lastError"]; ok && fmt.Sprint(errText) != "" {
				fmt.Printf("last error: %v\n", errText)
			}
			return
		}
	}
	fmt.Println(string(raw))
}
