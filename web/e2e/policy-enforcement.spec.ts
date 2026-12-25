import { expect, test, type Page } from "@playwright/test";
import { signIn } from "./people";

async function submit(page: Page, merchant: string, amount: string, category = "meals") {
  await page.getByRole("button", { name: "Transactions" }).click();
  await page.getByLabel("Merchant").fill(merchant);
  await page.getByLabel("Category").fill(category);
  await page.getByLabel("Amount").fill(amount);
  await page.getByRole("button", { name: "Submit transaction" }).click();
  return page.getByTestId("decision");
}

test("an admin policy edit is enforced on the next transaction", async ({ page }) => {
  await signIn(page, "admin");
  await expect(page.getByRole("heading", { name: "Spend policy version 1" })).toBeVisible();

  let decision = await submit(page, "Blue Fern Cafe", "40.00");
  await expect(decision).toContainText("Approved");
  await expect(decision).toContainText("Receipt required");
  await expect(decision).toContainText(/policy v1 · ledger #\d+/);

  await page.getByRole("button", { name: "Policy" }).click();
  await page.getByLabel("Limit for meals").fill("30.00");
  await page.getByLabel("Blocked merchants").fill("Blue Fern Cafe");
  await page.getByLabel("Receipt threshold").fill("50.00");
  await page.getByRole("button", { name: "Save as version 2" }).click();
  await expect(page.getByRole("status")).toHaveText("Saved policy version 2");

  decision = await submit(page, "blue fern cafe", "20.00");
  await expect(decision).toContainText("Declined");
  await expect(decision).toContainText('merchant "blue fern cafe" is blocked');
  await expect(decision).toContainText("policy v2");
  await expect(decision).not.toContainText("ledger #");

  decision = await submit(page, "Harbor Deli", "40.00");
  await expect(decision).toContainText("Needs approval");
  await expect(decision).toContainText("$40.00 exceeds the meals limit of $30.00");
  await expect(decision).not.toContainText("Receipt required");

  await page.getByRole("button", { name: "Policy" }).click();
  await page.getByLabel("Monthly budget for software").fill("55.00");
  await page.getByRole("button", { name: "Save as version 3" }).click();
  await expect(page.getByRole("status")).toHaveText("Saved policy version 3");
  await expect(page.getByText("$0.00 used")).toBeVisible();

  decision = await submit(page, "Cloudnest Software", "40.00", "software");
  await expect(decision).toContainText("Approved");
  decision = await submit(page, "Cloudnest Software", "15.01", "software");
  await expect(decision).toContainText("only $15.00 of the $55.00 monthly software budget is left");
  await expect(decision).not.toContainText("ledger #");

  await page.getByRole("button", { name: "Policy" }).click();
  await expect(page.getByText("$40.00 used")).toBeVisible();

  await page.getByRole("button", { name: "Ledger & audit" }).click();
  const audit = page.getByRole("row").filter({ hasText: "policy.update" });
  await expect(audit).toHaveCount(2);
  await expect(audit.first()).toContainText("admin@example.test");
  await expect(page.getByRole("row").filter({ hasText: "card:" })).toHaveCount(2);
});
