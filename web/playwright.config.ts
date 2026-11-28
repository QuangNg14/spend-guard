import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "e2e",
  timeout: 30_000,
  // The specs share one server and database.
  workers: 1,
  use: { baseURL: process.env.BASE_URL, browserName: "chromium", headless: true },
  reporter: "list",
});
