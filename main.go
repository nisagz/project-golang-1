package main

import (
	"database/sql"
	"log"
	"net/http"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/nisagz/project-golang-1/wallet"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:secret@localhost:5432/wallet?sslmode=disable"
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		log.Fatal(err)
	}
	// PostgreSQL allows 100 connections by default, so cap the pool
	db.SetMaxOpenConns(20)

	// sql.Open does not connect, so check the connection here
	if err := db.Ping(); err != nil {
		log.Fatalf("cannot reach database: %v", err)
	}

	addr := "localhost:8080"
	log.Printf("listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, wallet.NewHandler(wallet.NewService(db))))
}
