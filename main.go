package main

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"miniapp/sdk"

	_ "modernc.org/sqlite"
)

//go:embed web/*
var assets embed.FS

func main() {
	logger, closeLog, err := sdk.OpenLogger(os.Getenv("ZON_APP_LOG_PATH"))
	if err != nil {
		log.Fatal("cannot open billing application log")
	}
	defer closeLog()
	slog.SetDefault(logger)

	addr := os.Getenv("ZONAPP_LISTEN_ADDR")
	data := os.Getenv("ZON_APP_DATA_DIR")
	if data == "" {
		data = "/var/lib/zon-app"
	}
	db, err := sql.Open("sqlite", filepath.Join(data, "bills.sqlite")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		log.Fatal("open billing store: ", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		log.Fatal("initialize billing store: ", err)
	}
	var provider, office providerContextReader
	if os.Getenv("ZONAPP_LOCAL_FIXTURE") == "1" {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || host != "127.0.0.1" {
			log.Fatal("local fixture requires a loopback listener")
		}
		provider = fixtureContext
	} else {
		if legacyOrigin := os.Getenv("ZONAPP_PLATFORM_CONTEXT_ORIGIN"); legacyOrigin != "" {
			provider, err = platformContext(legacyOrigin)
			if err != nil {
				log.Fatal(err)
			}
		}
		if officeOrigin := os.Getenv("ZONAPP_OFFICE_CONTEXT_ORIGIN"); officeOrigin != "" {
			office, err = platformOfficeContext(officeOrigin)
			if err != nil {
				log.Fatal(err)
			}
		}
		if provider == nil && office == nil {
			log.Fatal("a billing context origin is required")
		}
	}
	mux := http.NewServeMux()
	service := &Service{db: db, providerContext: provider, officeContext: office, paymentOrigin: os.Getenv("ZONAPP_PLATFORM_CONTEXT_ORIGIN")}
	service.register(mux)
	web, err := fs.Sub(assets, "web")
	if err != nil {
		log.Fatal(err)
	}
	for _, prefix := range []string{"/app/mini-apps/" + Slug + "/", "/provider/mini-apps/" + Slug + "/"} {
		mux.Handle("GET "+prefix, http.StripPrefix(prefix, http.FileServer(http.FS(web))))
		sdk.RegisterWorkspaceHeader(mux, prefix)
	}
	sdk.RegisterHealth(mux, func(ctx context.Context) error {
		_, err := db.ExecContext(ctx, "BEGIN IMMEDIATE; ROLLBACK;")
		return err
	})
	server := sdk.NewServer(addr, mux)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server.RegisterOnShutdown(cancel)
	go service.runSchedules(ctx)
	slog.Info("bills_listening", "address", server.Addr)
	log.Fatal(server.ListenAndServe())
}

func fixtureContext(r *http.Request, rosterZone string) (ProviderContext, error) {
	if r.Header.Get("X-Appliance-Operator-User-ID") != "22222222222222222222222222222222" ||
		r.Header.Get("X-Appliance-Operator-Account-ID") != "fixture-a" ||
		r.URL.Query().Get("provider_id") != "fixture-provider" {
		return ProviderContext{}, ErrForbidden
	}
	out := ProviderContext{
		App: Slug, Account: "fixture-a", Provider: "fixture-provider",
		User: r.Header.Get("X-Appliance-Operator-User-ID"), Method: r.Method, Name: "Fixture provider",
		Role: "provider-admin", ProviderType: "internal", Participation: "allowed",
		ManagedZonities: []ManagedZonity{{ID: "fixture-zonity", Name: "Fixture Zonity"}},
	}
	if rosterZone != "" {
		if rosterZone != "fixture-zonity" || r.Method == http.MethodPatch {
			return ProviderContext{}, ErrForbidden
		}
		out.Roster = &BillingRoster{ZonityName: "Fixture Zonity", Members: []BillingMember{{ID: "11111111111111111111111111111111", PhoneSuffix: "0123"}}}
	}
	return out, nil
}
