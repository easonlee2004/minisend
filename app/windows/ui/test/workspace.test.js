// @vitest-environment happy-dom
import { it, expect, vi, beforeEach, afterEach } from "vitest";
import { mount, flushPromises } from "@vue/test-utils";
import App from "../src/App.vue";
const runtime = vi.hoisted(() => ({ ByName: vi.fn(), On: vi.fn() }));
vi.mock("@wailsio/runtime", () => ({ Call: runtime, Events: runtime }));
let state, update, wrapper;
beforeEach(() => {
  window.history.replaceState({}, "", "/");
  state = {
    Version: 1,
    Config: {
      Name: "PC",
      View: "grid",
      Theme: "system",
      Dir: "D:/test",
      Policy: "rename",
    },
    Peers: [{ Key: "k", Online: true, Name: "phone", Addr: "127.0.0.1" }],
    Target: "k",
    Items: ["album/first.txt", "other.txt"].map((Name) => ({
      Path: Name,
      Name,
      Size: 5,
    })),
  };
  runtime.On.mockImplementation((name, cb) => {
    update = cb;
    return () => {};
  });
  runtime.ByName.mockReset().mockImplementation(async (name) =>
    name.endsWith(".Snapshot") ? structuredClone(state) : undefined,
  );
});
afterEach(() => wrapper?.unmount());
async function open() {
  wrapper = mount(App);
  await flushPromises();
}
it("retains the entire batch when navigating a subfolder", async () => {
  await open();
  await wrapper.find(".item").trigger("click");
  expect(wrapper.findAll(".item")).toHaveLength(1);
  expect(wrapper.get("footer").text()).toContain("2 个文件");
  await wrapper.get("footer button").trigger("click");
  expect(runtime.ByName).toHaveBeenCalledWith("main.Bridge.Send", "k");
});
it.each(["grid", "list"])(
  "removes one entry immediately in %s",
  async (view) => {
    state.Config.View = view;
    state.Items[0].Name = "album/trip/first.txt";
    state.Items.push({ Name: "album/keep", Path: "keep", Size: 3 });
    runtime.ByName.mockImplementation(async (name, paths) => {
      if (name.endsWith(".Snapshot")) return structuredClone(state);
      if (name.endsWith(".Remove")) {
        state.Items = state.Items.filter((item) => !paths.includes(item.Path));
        state.Version++;
      }
    });
    await open();
    expect(wrapper.find('input[type="checkbox"]').exists()).toBe(false);
    async function click(selector) {
      await wrapper.get(selector).trigger("click");
      await flushPromises();
    }
    await click('[title="album"]');
    await click('[title="trip"]');
    await click('[aria-label="移除 first.txt"]');
    expect(wrapper.get('[title="keep"]').exists()).toBe(true);
    expect(wrapper.get("footer").text()).toContain("2 个文件 · 8 B");
    await click('[aria-label="返回上一级"]');
    await click('[aria-label="移除 album"]');
    expect(wrapper.findAll(".item")).toHaveLength(1);
    await click('[aria-label="移除 other.txt"]');
    expect(wrapper.get("footer button").element.disabled).toBe(true);
  },
);
it("blocks stale targets and waits for reconfirmation even after recovery", async () => {
  await open();
  for (const online of [false, true]) {
    state.Version++;
    state.Peers[0].Online = online;
    await update();
    expect(wrapper.get("footer button").element.disabled).toBe(!online);
    expect(wrapper.findAll(".item")).toHaveLength(2);
  }
  expect(
    runtime.ByName.mock.calls.every(([name]) => !name.endsWith(".Send")),
  ).toBe(true);
});
it("shows summary history inside transfers without active file names", async () => {
  state.History = [
    {
      Peer: "phone",
      Direction: "receive",
      When: new Date().toISOString(),
      Count: 2,
      Total: 10,
      Result: "已完成",
    },
  ];
  await open();
  await wrapper.findAll("header button")[1].trigger("click");
  await wrapper.findAll(".transfers button")[1].trigger("click");
  expect(wrapper.text()).toContain("接收自 phone");
  expect(wrapper.text()).not.toContain("other.txt");
});
it("submits only checked IDs with a request-scoped policy", async () => {
  window.history.replaceState({}, "", "/?receive=one");
  state.Offer = {
    ID: "one",
    Peer: "phone",
    Files: ["fileA", "fileB"].map((id) => ({ id, fileName: id, size: 10 })),
  };
  runtime.ByName.mockImplementation(async (name) =>
    name.endsWith(".Snapshot")
      ? structuredClone(state)
      : name.endsWith(".Conflicts")
        ? ["fileB"]
        : undefined,
  );
  await open();
  await new Promise((resolve) => setTimeout(resolve, 230));
  await wrapper.get("select").setValue("skip");
  expect(wrapper.text()).toContain("将接收 1 项");
  await wrapper.findAll(".entry input")[1].setValue(false);
  await wrapper.get(".primary").trigger("click");
  expect(runtime.ByName).toHaveBeenCalledWith(
    "main.Bridge.Decide",
    "one",
    ["fileA"],
    "D:/test",
    "skip",
  );
});

it("keeps nonempty groups visible and guards both retry actions", async () => {
  const task = {
    ID: "x",
    Peer: "phone",
    Direction: "send",
    Total: 5,
    Count: 1,
    Bytes: 2,
    Saved: 0,
  };
  state.Queue = [{ ...task, ID: "y", Result: "等待发送" }];
  state.Exceptions = [
    {
      ...task,
      Unknown: true,
      Retryable: true,
      Issues: [{ Name: "lost", State: "unknown", Reason: "disconnect" }],
    },
  ];
  await open();
  await wrapper.findAll("header button")[1].trigger("click");
  expect(wrapper.findAll("h3").map((h) => h.text())).toEqual([
    "等待队列 · 1",
    "异常任务 · 1",
  ]);
  expect(wrapper.findAll("article")[0].text()).not.toContain("剩余");
  const retry = wrapper
    .findAll("button")
    .filter((b) => b.text() === "一键重发");
  expect(retry).toHaveLength(2);
  await retry[1].trigger("click");
  expect(runtime.ByName).not.toHaveBeenCalledWith(
    "main.Bridge.Retry",
    "x",
    true,
  );
  await wrapper.get(".shade .primary").trigger("click");
  expect(runtime.ByName).toHaveBeenCalledWith("main.Bridge.Retry", "x", true);
});
