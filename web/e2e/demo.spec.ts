import { expect, test } from "@playwright/test";
import { signIn, tokens } from "./people";

test("the public demo lets a visitor in with one click, even after a reset replaced the tokens", async ({ page }) => {
  let token = "sgp_from_before_the_reset";
  await page.route("**/demo.json", (route) => route.fulfill({ json: [{ name: "a manager", does: "approve", token }] }));
  await page.goto("/");
  const enter = page.getByRole("button", { name: "Enter as a manager" });
  await expect(enter).toBeVisible();
  token = tokens.manager;
  await enter.click();
  await expect(page.getByRole("banner").getByText("manager@example.test", { exact: true })).toBeVisible();
});

test("without the demo's file, a token is the only way in", async ({ page }) => {
  const asked = page.waitForResponse("**/demo.json");
  await page.goto("/");
  expect((await asked).status()).toBe(404);
  await expect(page.getByLabel("Access token")).toBeVisible();
  await expect(page.getByRole("button", { name: /^Enter as/ })).toHaveCount(0);
});

test("every page fits a phone", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page, "admin");
  for (const tab of ["Policy", "Transactions", "Expenses", "Ledger & audit"]) {
    await page.getByRole("button", { name: tab }).click();
    await expect(page.locator("table, fieldset").first()).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), tab).toBe(0);
  }
});
