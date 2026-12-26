package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"syscall"

	"drivedeck/backend/internal/auth"
	"drivedeck/backend/internal/config"
	"drivedeck/backend/internal/database"
	"drivedeck/backend/internal/server"
	"golang.org/x/term"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "reset-password" {
		resetPassword(os.Args[2:])
		return
	}
	settings, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	application, err := server.New(context.Background(), settings)
	if err != nil {
		log.Fatal(err)
	}
	address := ":8080"
	if value := os.Getenv("DRIVEDECK_LISTEN_ADDR"); value != "" {
		address = value
	}
	log.Printf("DriveDeck listening on %s", address)
	log.Fatal(http.ListenAndServe(address, application.Handler()))
}

func resetPassword(arguments []string) {
	flags := flag.NewFlagSet("reset-password", flag.ExitOnError)
	databasePath := flags.String("database", "/data/drivedeck.db", "SQLite database path")
	flags.Parse(arguments)
	if term.IsTerminal(int(os.Stdin.Fd())) {
		passwordBytes, err := term.ReadPassword(int(syscall.Stdin))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stderr)
		password := string(passwordBytes)
		resetPasswordWithValue(*databasePath, password)
		return
	}
	log.Fatal("reset-password requires an interactive terminal so the new password is not echoed")
}

func resetPasswordWithValue(databasePath, password string) {
	db, err := database.Open(context.Background(), databasePath)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	if err := auth.NewStore(db).ResetPassword(context.Background(), password); err != nil {
		log.Fatal(err)
	}
	fmt.Println("owner password reset")
}
