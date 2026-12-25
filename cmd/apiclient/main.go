// Command apiclient registers an agent for the v1 API and prints its bearer token once, or revokes it.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/QuangNg14/spend-guard/store"
)

func main() {
	id := flag.String("id", "", "client id, for example expense-bot")
	scopes := flag.String("scopes", "check_policy", "comma-separated v1 methods: check_policy, submit_expense")
	ttl := flag.Duration("ttl", 90*24*time.Hour, "how long the token works")
	revoke := flag.Bool("revoke", false, "revoke the client's token instead")
	by := flag.String("by", "command line", "who is running this, for the audit log")
	flag.Parse()
	if *id == "" {
		log.Fatal("-id is required")
	}
	ctx := context.Background()
	db, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	if *revoke {
		if err := store.DeleteClient(ctx, db, *by, *id); err != nil {
			log.Fatal(err)
		}
		return
	}
	token, err := store.CreateClient(ctx, db, *by, *id, strings.Split(*scopes, ","), *ttl)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(token)
}
