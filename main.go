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
	dsn := os.Getenv("DATABASE_URL") //อ่านตัวแปร environment ชื่อ DATABASE_URL ถ้าไม่ได้ตั้งไว้จะได้ข้อความว่าง
	if dsn == "" {
		dsn = "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable"
	} //ใช้ค่าเริ่มต้นแทน DSN (connection string) อ่านเป็นส่วน ๆ ได้ว่า user:password@host:port/database ส่วน sslmode=disable ปิด SSL เพราะเป็นเครื่องตัวเอง

	db, err := sql.Open("pgx", dsn) //สร้าง connection pool (กลุ่ม connection ที่ใช้ซ้ำ) แต่ยังไม่ได้ต่อจริง
	if err != nil {
		log.Fatal(err) //ถ้า error พิมพ์ข้อความแล้วปิดโปรแกรม
	}
	// PostgreSQL allows 100 connections by default, so cap the pool
	db.SetMaxOpenConns(20) //จำกัดไม่ให้เปิด connection เกิน 20 เพราะ PostgreSQL รับได้ 100 ตามค่าเริ่มต้น

	// sql.Open does not connect, so check the connection here
	if err := db.Ping(); err != nil {
		log.Fatalf("cannot reach database: %v", err)
	} //ลองต่อจริง ถ้าต่อไม่ได้ (รหัสผ่านผิด หรือ server ไม่รัน) จะรู้ตั้งแต่เริ่มโปรแกรม

	addr := "localhost:8080"            //รับ request เฉพาะจากเครื่องตัวเอง
	log.Printf("listening on %s", addr) //พิมพ์ข้อความ ซึ่งเป็นสัญญาณว่า server พร้อมแล้ว

	//อ่านจากในออกนอก: สร้าง service จาก db แล้วสร้าง handler จาก service แล้วเริ่ม server ซึ่งจะค้างรอ request log.Fatal ครอบไว้เพราะฟังก์ชันนี้คืนค่าเมื่อ server หยุดเท่านั้น
	log.Fatal(http.ListenAndServe(addr, wallet.NewHandler(wallet.NewService(db))))
}
