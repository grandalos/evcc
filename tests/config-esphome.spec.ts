import { test, expect } from "@playwright/test";
import { start, stop, baseUrl } from "./evcc";
import { expectModalVisible } from "./utils";

test.use({ baseURL: baseUrl() });
test.afterEach(async () => {
  await stop();
});

test("ESPHome sensor selectors", async ({ page }) => {
  await start("config-grid-only.evcc.yaml");
  await page.route("**/api/config/service/esphome/entities?**", async (route) => {
    const params = new URL(route.request().url()).searchParams;
    if (params.get("key") !== "example+/key=") {
      await route.fulfill({ json: [] });
      return;
    }
    const unit = params.get("unit");
    if (unit === "V") {
      await route.fulfill({
        json: [1, 2, 3].map((phase) => ({
          value: `Voltage L${phase}`,
          hint: "230 V",
          match: true,
        })),
      });
      return;
    }
    await route.fulfill({
      json: [
        { value: "Net Power", label: "Net Power", hint: `123 ${unit}`, match: true },
        { value: "sensor_b", label: "Sensor B", hint: `456 ${unit}`, match: true },
      ],
    });
  });
  await page.goto("/#/config");
  await page.getByRole("button", { name: "Add additional meter" }).click();
  const modal = page.getByTestId("meter-modal");
  await expectModalVisible(modal);
  await modal.getByLabel("Manufacturer").selectOption("ESPHome Native API");
  await modal.getByLabel("IP address or hostname").fill("esphome.local");
  const key = modal.getByLabel("API encryption key");
  await expect(key).toHaveAttribute("type", "password");
  await key.fill("example+/key=");
  await key.press("Tab");
  await expect(modal.getByLabel("Net power", { exact: true })).toBeFocused();
  await modal.getByRole("button", { name: "Show advanced settings" }).click();
  for (const label of [
    "Net power",
    "Energy meter reading",
    "Reverse energy meter reading",
    "L1 current",
    "L2 current",
    "L3 current",
    "L1 power",
    "L2 power",
    "L3 power",
  ]) {
    const field = modal.getByRole("combobox", { name: new RegExp(`^${label}( optional)?$`) });
    await field.click();
    const option = modal.getByRole("option", { name: /Net Power/ });
    await expect(option).toBeVisible();
    await option.click();
    await expect(field).toHaveValue("Net Power");
  }
  for (const phase of [1, 2, 3]) {
    const field = modal.getByRole("combobox", { name: `L${phase} voltage optional` });
    await field.click();
    const suggestions = modal.getByRole("listbox", { name: "Suggestions" });
    await expect(suggestions.getByRole("option")).toHaveCount(3);
    const last = suggestions.getByRole("option", { name: /Voltage L3/ });
    await last.scrollIntoViewIfNeeded();
    await expect(last).toBeInViewport({ ratio: 1 });
    await suggestions.getByRole("option", { name: new RegExp(`Voltage L${phase}`) }).click();
    await expect(field).toHaveValue(`Voltage L${phase}`);
  }
});
