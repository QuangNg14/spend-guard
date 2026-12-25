// Command person gives someone access to the UI and prints their bearer token once, or ends their access.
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
	id := flag.String("id", "", "email address")
	roles := flag.String("roles", "", "comma-separated: admin, approver, finance, operator; none lets them submit their own expenses")
	ttl := flag.Duration("ttl", 7*24*time.Hour, "how long the token works")
	revoke := flag.Bool("revoke", false, "end this person's access instead")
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
		if err := store.RevokePerson(ctx, db, *by, *id); err != nil {
			log.Fatal(err)
		}
		return
	}
	token, err := store.IssueToken(ctx, db, *by, *id, strings.FieldsFunc(*roles, func(r rune) bool { return r == ',' }), *ttl)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(token)
}
