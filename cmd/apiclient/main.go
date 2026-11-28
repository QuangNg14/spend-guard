// Command apiclient registers an agent for the v1 API and prints its bearer token once.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/QuangNg14/spend-guard/store"
)

func main() {
	id := flag.String("id", "", "client id, for example expense-bot")
	scopes := flag.String("scopes", "check_policy", "comma-separated v1 methods: check_policy, submit_expense")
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
	token, err := store.CreateClient(ctx, db, *id, strings.Split(*scopes, ","))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(token)
}
