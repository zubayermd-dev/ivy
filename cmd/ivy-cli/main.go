package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
)

type loginResp struct {
	Token string `json:"token"`
}

func main() {
	base := os.Getenv("IVY_URL")
	if base == "" {
		base = "http://localhost:8080"
	}
	token := os.Getenv("IVY_TOKEN")

	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	switch cmd {
	case "send":
		fs := flag.NewFlagSet("send", flag.ExitOnError)
		iccid := fs.String("modem", "auto", "modem ICCID or 'auto'")
		phone := fs.String("to", "", "phone number")
		msg := fs.String("msg", "", "message")
		fs.Parse(os.Args[2:])
		if *phone == "" || *msg == "" {
			fmt.Println("Usage: ivy-cli send -to +123 -msg \"hello\"")
			os.Exit(1)
		}
		bodyBytes, _ := json.Marshal(map[string]string{"phone": *phone, "message": *msg})
		body := string(bodyBytes)
		req, _ := http.NewRequest("POST", base+"/api/v1/modems/"+*iccid+"/send", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			fmt.Println("Error:", err)
			os.Exit(1)
		}
		defer resp.Body.Close()
		fmt.Println("Status:", resp.Status)
	case "sms":
		fs := flag.NewFlagSet("sms", flag.ExitOnError)
		fs.Parse(os.Args[2:])
		req, _ := http.NewRequest("GET", base+"/api/v1/sms", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			fmt.Println("Error:", err)
			os.Exit(1)
		}
		defer resp.Body.Close()
		buf := make([]byte, 4096)
		n, _ := resp.Body.Read(buf)
		fmt.Println(string(buf[:n]))
	case "login":
		fs := flag.NewFlagSet("login", flag.ExitOnError)
		user := fs.String("user", "", "username")
		pass := fs.String("pass", "", "password")
		fs.Parse(os.Args[2:])
		bodyBytes, _ := json.Marshal(map[string]string{"username": *user, "password": *pass})
		body := string(bodyBytes)
		resp, err := http.Post(base+"/api/v1/login", "application/json", strings.NewReader(body))
		if err != nil {
			fmt.Println("Error:", err)
			os.Exit(1)
		}
		defer resp.Body.Close()
		var lr loginResp
		json.NewDecoder(resp.Body).Decode(&lr)
		fmt.Println("Token:", lr.Token)
	default:
		fmt.Println("Usage: ivy-cli [send|sms|login]")
	}
}
