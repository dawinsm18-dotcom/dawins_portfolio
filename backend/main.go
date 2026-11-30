package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"net/smtp"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

type ContactRequest struct {
	FirstName  string `json:"firstName"`
	LastName   string `json:"lastName"`
	Email      string `json:"email"`
	Message    string `json:"message"`
	Permission bool   `json:"permission"`
}

type APIResponse struct {
	Success   bool   `json:"success"`
	Message   string `json:"message"`
	EmailSent bool   `json:"emailSent"`
}

var db *pgxpool.Pool

func respond(w http.ResponseWriter, status int, data APIResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(data); err != nil {
		log.Printf("JSON response error: %v", err)
	}
}

func enableCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "http://localhost:5173")
		w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func sendEmail(contact ContactRequest) error {
	host := os.Getenv("SMTP_HOST")
	port := os.Getenv("SMTP_PORT")
	username := os.Getenv("SMTP_EMAIL")
	password := os.Getenv("SMTP_PASSWORD")
	recipient := os.Getenv("CONTACT_TO")

	if host == "" || port == "" || username == "" ||
		password == "" || recipient == "" {
		return fmt.Errorf("email configuration is incomplete")
	}

	auth := smtp.PlainAuth("", username, password, host)

	body := fmt.Sprintf(
		"New portfolio contact message\n\nName: %s %s\nEmail: %s\n\nMessage:\n%s",
		contact.FirstName,
		contact.LastName,
		contact.Email,
		contact.Message,
	)

	emailMessage := []byte(
		"From: " + username + "\r\n" +
			"To: " + recipient + "\r\n" +
			"Reply-To: " + contact.Email + "\r\n" +
			"Subject: New Portfolio Contact Message\r\n" +
			"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
			body,
	)

	return smtp.SendMail(
		host+":"+port,
		auth,
		username,
		[]string{recipient},
		emailMessage,
	)
}

func contactHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respond(w, http.StatusMethodNotAllowed, APIResponse{
			Message: "Method not allowed",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

	var contact ContactRequest

	if err := json.NewDecoder(r.Body).Decode(&contact); err != nil {
		respond(w, http.StatusBadRequest, APIResponse{
			Message: "Invalid request",
		})
		return
	}

	contact.FirstName = strings.TrimSpace(contact.FirstName)
	contact.LastName = strings.TrimSpace(contact.LastName)
	contact.Email = strings.TrimSpace(contact.Email)
	contact.Message = strings.TrimSpace(contact.Message)

	if contact.FirstName == "" ||
		contact.LastName == "" ||
		contact.Email == "" ||
		contact.Message == "" {
		respond(w, http.StatusBadRequest, APIResponse{
			Message: "All fields are required",
		})
		return
	}

	if len(contact.FirstName) > 100 ||
		len(contact.LastName) > 100 ||
		len(contact.Email) > 254 ||
		len(contact.Message) > 10000 {
		respond(w, http.StatusBadRequest, APIResponse{
			Message: "Input is too long",
		})
		return
	}

	if _, err := mail.ParseAddress(contact.Email); err != nil ||
		strings.ContainsAny(contact.Email, "\r\n") {
		respond(w, http.StatusBadRequest, APIResponse{
			Message: "Invalid email address",
		})
		return
	}

	if !contact.Permission {
		respond(w, http.StatusBadRequest, APIResponse{
			Message: "Permission is required",
		})
		return
	}

	// 1. Save message to PostgreSQL.
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	_, err := db.Exec(ctx, `
		INSERT INTO contacts
		(first_name, last_name, email, message)
		VALUES ($1, $2, $3, $4)
	`,
		contact.FirstName,
		contact.LastName,
		contact.Email,
		contact.Message,
	)

	if err != nil {
		log.Printf("Database error: %v", err)

		respond(w, http.StatusInternalServerError, APIResponse{
			Message: "Unable to save message",
		})
		return
	}

	log.Println("Message saved in PostgreSQL")

	// 2. Send Gmail notification.
	err = sendEmail(contact)

	if err != nil {
		log.Printf("Email error: %v", err)

		respond(w, http.StatusOK, APIResponse{
			Success:   true,
			EmailSent: false,
			Message:   "Message saved in database, but email notification failed",
		})
		return
	}

	respond(w, http.StatusOK, APIResponse{
		Success:   true,
		EmailSent: true,
		Message:   "Message sent and saved successfully!",
	})
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	respond(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "Go API is running",
	})
}

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("Warning: .env file not found")
	}

	databaseURL := os.Getenv("DATABASE_URL")

	if databaseURL == "" {
		log.Fatal("DATABASE_URL is missing")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var err error

	db, err = pgxpool.New(ctx, databaseURL)
	if err != nil {
		log.Fatal("Database connection error:", err)
	}
	defer db.Close()

	if err := db.Ping(ctx); err != nil {
		log.Fatal("PostgreSQL connection failed:", err)
	}

	log.Println("PostgreSQL connected successfully!")

	// Automatically create contacts table.
	_, err = db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS contacts (
			id BIGSERIAL PRIMARY KEY,
			first_name VARCHAR(100) NOT NULL,
			last_name VARCHAR(100) NOT NULL,
			email VARCHAR(254) NOT NULL,
			message TEXT NOT NULL,
			created_at TIMESTAMPTZ DEFAULT NOW()
		)
	`)

	if err != nil {
		log.Fatal("Table creation failed:", err)
	}

	log.Println("Contacts table ready!")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/contact", contactHandler)
	mux.HandleFunc("/api/health", healthHandler)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Go API running at http://localhost:%s", port)

	err = http.ListenAndServe(":"+port, enableCORS(mux))
	if err != nil {
		log.Fatal(err)
	}
}
