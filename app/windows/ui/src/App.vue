<script setup lang="ts">
import { ref, computed, watch, onMounted, onUnmounted } from "vue";
import { Call, Events } from "@wailsio/runtime";
import logoMark from "../../../assets/img/logo-mark.png";
import {
  ArrowDownToLine,
  ArrowUpFromLine,
  FilePlus2,
  FolderPlus,
  RefreshCw,
  Plus,
  Monitor,
  Folder,
  Check,
  LayoutGrid,
  List,
  FileText,
  Trash2,
  X,
  Settings2,
  Radio,
  Info,
  ArrowLeft,
  Inbox,
  FileVideo,
  FileImage,
  Clock3,
  WifiOff,
  FileStack,
} from "lucide-vue-next";
type Item = { Name: string; Path: string; Size: number };
type Rec = {
  Direction: string;
  Peer: string;
  Result: string;
  Count: number;
  Total: number;
  When: string;
  Saved: number;
  Denied: number;
};
type Task = Rec & {
  ID: string;
  File: string;
  Bytes: number;
  Speed: number;
  Updated: number;
  Remaining: number;
  Retry: boolean;
  Retryable: boolean;
  Unknown: boolean;
  Message: string;
  Issues?: { State: string; Reason: string; Name: string }[];
};
type Config = {
  Name: string;
  Dir: string;
  Policy: string;
  Notify: string;
  Theme: string;
  View: string;
  Exit: boolean;
  Port: number;
  Limit: number;
};
type State = {
  Version: number;
  Config: Config;
  Peers: { Key: string; Name: string; Addr: string; Online: boolean }[];
  Target: string;
  Items: Item[];
  Send?: Task;
  Receive?: Task;
  History: Rec[];
  Queue: Task[];
  Exceptions: Task[];
  Problem: string;
  Offer?: {
    ID: string;
    Peer: string;
    Files: { id: string; fileName: string; size: number }[];
  };
};
const receive = new URLSearchParams(location.search).get("receive");
const s = ref<State>(),
  error = ref(""),
  page = ref(0),
  cat = ref(0),
  history = ref(false),
  direct = ref(""),
  connect = ref(false),
  dir = ref(""),
  policy = ref("rename"),
  accept = ref<string[]>([]),
  prefix = ref(""),
  draft = ref<Config>(),
  previews = ref<Record<string, string>>({});
const tabs = ["设备", "传输", "设置"],
  categories = ["常规", "发送", "接收", "网络", "关于"],
  categoriesIcons = [Settings2, ArrowUpFromLine, ArrowDownToLine, Radio, Info];
const raw = (name: string, ...args: unknown[]) =>
  Call.ByName("main.Bridge." + name, ...args);
async function sync() {
  try {
    const data: State = await raw("Snapshot");
    if (s.value && data.Version <= s.value.Version) return;
    if (!draft.value) draft.value = { ...data.Config };
    if (!s.value) {
      dir.value = data.Config.Dir;
      policy.value = data.Config.Policy;
      accept.value = data.Offer?.Files.map((f) => f.id) ?? [];
    }
    s.value = data;
    const currentPaths = new Set(data.Items.map((i) => i.Path));
    for (const path of Object.keys(previews.value))
      if (!currentPaths.has(path)) delete previews.value[path];
    while (
      prefix.value &&
      !data.Items.some((it) => it.Name.startsWith(prefix.value))
    )
      prefix.value = parentFolder(prefix.value);
  } catch (e) {
    error.value = String(e);
  }
}
async function run(name: string, ...args: unknown[]) {
  try {
    error.value = "";
    const result = await raw(name, ...args);
    await sync();
    return result ?? true;
  } catch (e) {
    error.value = String(e);
    return false;
  }
}
const tasks = computed(() =>
  [s.value?.Send, s.value?.Receive].filter((x): x is Task => !!x),
);
const groups = computed(() =>
  [
    { name: "正在传输", items: tasks.value },
    { name: "等待队列", items: s.value?.Queue ?? [] },
    { name: "异常任务", items: s.value?.Exceptions ?? [] },
  ].filter((g) => g.items.length),
);
const pending = ref(new Set<string>());
const now = ref(Date.now());
const tick = window.setInterval(() => (now.value = Date.now()), 1000);
const labels: Record<string, string> = {
  unknown: "结果未知",
  failed: "失败",
  unsent: "未发送",
  blocked: "已跳过",
  unavailable: "来源不可用",
};
function percent(t: Task) {
  return t.Total
    ? Math.min(100, Math.floor((100 * t.Bytes) / t.Total))
    : t.Count
      ? Math.floor((100 * t.Saved) / t.Count)
      : 0;
}
function retry(t: Task) {
  async function send(include: boolean) {
    if (pending.value.has(t.ID)) return;
    pending.value.add(t.ID);
    try {
      await run("Retry", t.ID, include);
    } finally {
      pending.value.delete(t.ID);
    }
  }
  if (t.Unknown) {
    confirmAction.value = {
      text: "部分文件可能已送达，是否一并重发？可能产生重复文件。",
      label: "包含未知项",
      action: () => send(true),
      other: t.Issues?.some((i) => ["failed", "unsent"].includes(i.State))
        ? () => send(false)
        : undefined,
      otherLabel: "排除未知项",
    };
  } else void send(false);
}
function dequeue(t: Task) {
  confirmAction.value = {
    text: t.Retry ? "取消本次重发排队？" : "取消排队并将文件放回首页？",
    label: t.Retry ? "取消重发" : "取消并放回清单",
    action: () => run("Dequeue", t.ID, !t.Retry),
    other: t.Retry ? undefined : () => run("Dequeue", t.ID, false),
    otherLabel: "仅取消",
  };
}
const target = computed(() =>
  s.value?.Peers?.find((p) => p.Key === s.value?.Target),
);
const batch = computed(() => s.value?.Items ?? []);
const sum = (items: Item[]) => items.reduce((n, i) => n + i.Size, 0);
const existing = ref<string[]>([]),
  checking = ref(false),
  folderError = ref("");
watch(dir, (path, _, cleanup) => {
  if (!receive) return;
  checking.value = true;
  folderError.value = "";
  let active = true;
  const timer = setTimeout(async () => {
    try {
      const ids = await raw("Conflicts", receive, path);
      if (active) existing.value = ids ?? [];
    } catch (e) {
      if (active) folderError.value = String(e);
    } finally {
      if (active) checking.value = false;
    }
  }, 180);
  cleanup(() => {
    active = false;
    clearTimeout(timer);
  });
});
const conflicts = computed(
  () => accept.value.filter((id) => existing.value.includes(id)).length,
);
const accepted = computed(
  () =>
    s.value?.Offer?.Files.filter(
      (f) =>
        accept.value.includes(f.id) &&
        (policy.value !== "skip" || !existing.value.includes(f.id)),
    ) ?? [],
);
function size(n: number) {
  let i = 0;
  while (n >= 1024 && i < 4) {
    n /= 1024;
    i++;
  }
  return (i ? n.toFixed(1) : n) + " " + ["B", "KB", "MB", "GB", "TB"][i];
}
type Row = { name: string; folder: boolean; items: Item[]; id: string };
const visible = computed(
  () => s.value?.Items.filter((it) => it.Name.startsWith(prefix.value)) ?? [],
);
const rows = computed(() => {
  const map = new Map<string, Row>();
  for (const it of visible.value) {
    let [name, ...rest] = it.Name.slice(prefix.value.length).split("/");
    const folder = !!rest.length,
      id = folder ? "folder:" + name : it.Path;
    if (!map.has(id)) map.set(id, { name, folder, items: [], id });
    map.get(id)!.items.push(it);
  }
  return [...map.values()];
});
const parentFolder = (path: string) =>
  path.slice(0, path.lastIndexOf("/", path.length - 2) + 1);
const remove = (row: Row) =>
  run(
    "Remove",
    row.items.map((it) => it.Path),
  );
async function apply(k: keyof Config, val: unknown) {
  if (await run("Configure", { ...s.value!.Config, [k]: val }))
    draft.value = { ...draft.value, [k]: s.value!.Config[k] } as Config;
  else if (!["Name", "Dir", "Port"].includes(k))
    draft.value = { ...draft.value, [k]: s.value!.Config[k] } as Config;
}
async function folder(temp: boolean) {
  const p = await run("Folder");
  if (typeof p === "string" && p) {
    if (temp) dir.value = p;
    else draft.value!.Dir = p;
  }
}
function key(e: KeyboardEvent) {
  if (
    receive ||
    page.value ||
    e.target instanceof HTMLInputElement ||
    e.target instanceof HTMLSelectElement
  )
    return;
  if (e.ctrlKey && e.key.toLowerCase() === "v") {
    e.preventDefault();
    run("Paste");
  }
}
const preview = new IntersectionObserver((entries) =>
  entries.forEach(async (entry) => {
    const path = (entry.target as HTMLElement).dataset.path;
    if (!entry.isIntersecting || !path || path in previews.value) return;
    previews.value[path] = "";
    try {
      const img = await raw("Preview", path);
      if (path in previews.value) previews.value[path] = img;
    } catch {}
  }),
);
const vPreview = {
  mounted(el: HTMLElement) {
    preview.observe(el);
  },
  unmounted(el: HTMLElement) {
    preview.unobserve(el);
  },
};
function changeLimit(e: Event) {
  const input = e.target as HTMLInputElement;
  if (!input.validity.valid) {
    input.value = String(s.value!.Config.Limit);
    error.value = "请输入 1 至 32 的整数";
    return;
  }
  void apply("Limit", input.valueAsNumber);
}
const confirmAction = ref<{
  text: string;
  action: () => void;
  label?: string;
  otherLabel?: string;
  other?: () => void;
}>();
function ask(text: string, action: () => void) {
  confirmAction.value = { text, action };
}
const off = Events.On("changed", sync);
onMounted(() => {
  sync();
  window.addEventListener("keydown", key);
});
onUnmounted(() => {
  window.clearInterval(tick);
  off();
  preview.disconnect();
  window.removeEventListener("keydown", key);
});
watch(
  () => s.value?.Config.Theme,
  (t) =>
    (document.documentElement.style.colorScheme =
      t === "system" ? "light dark" : t || "light dark"),
);
</script>
<template>
  <div v-if="error || s?.Problem" class="alert" role="alert">
    {{ error || s?.Problem
    }}<button
      @click="
        error = '';
        run('Dismiss');
      "
    >
      <X />
    </button>
  </div>
  <main v-if="s && draft">
    <section v-if="receive" class="receive panel">
      <template v-if="s.Offer?.ID === receive">
        <h2><ArrowDownToLine /> {{ s.Offer.Peer }}</h2>
        <label
          ><input
            type="checkbox"
            :checked="accept.length === s.Offer.Files.length"
            :indeterminate="
              !!accept.length && accept.length < s.Offer.Files.length
            "
            @change="
              accept =
                accept.length === s.Offer.Files.length
                  ? []
                  : s.Offer.Files.map((f) => f.id)
            "
          />将接收 {{ accepted.length }} 项 ·
          {{ size(accepted.reduce((n, i) => n + i.size, 0))
          }}<small v-if="conflicts">{{ conflicts }} 项重名</small></label
        >
        <small v-if="folderError" role="alert">{{ folderError }}</small>
        <div class="scroll">
          <label v-for="f in s.Offer.Files" :key="f.id" class="entry"
            ><input
              type="checkbox"
              v-model="accept"
              :value="f.id"
            /><FileText /><span class="grow">{{ f.fileName }}</span
            ><small>{{ size(f.size) }}</small></label
          >
        </div>
        <div class="line">
          <small>本次保存至</small><input class="grow" v-model="dir" /><button
            @click="folder(true)"
          >
            浏览
          </button>
        </div>
        <div class="line">
          重名时<select v-model="policy">
            <option value="rename">自动重命名</option>
            <option value="skip">跳过</option>
            <option value="overwrite">覆盖</option></select
          ><span class="grow" /><button
            @click="run('Decide', receive, [], dir, policy)"
          >
            拒绝</button
          ><button
            class="primary"
            :disabled="!accepted.length || checking || !!folderError"
            @click="
              policy === 'overwrite'
                ? ask(
                    '当前有 ' + conflicts + ' 项重名。允许覆盖同名文件？',
                    () => run('Decide', receive, accept, dir, policy),
                  )
                : run('Decide', receive, accept, dir, policy)
            "
          >
            接收
          </button>
        </div>
      </template>
      <p v-else>请求已处理或已失效</p>
    </section>
    <template v-else>
      <header>
        <strong
          ><span class="logo"><img :src="logoMark" alt="" /></span
          >MiniSend</strong
        ><button
          v-for="(t, i) in tabs"
          :class="{ current: i === page }"
          @click="page = i"
        >
          {{ t
          }}<b v-if="i === 1 && tasks.length">{{ tasks.length }}</b></button
        ><small class="grow right">{{ s.Config.Name }}</small>
      </header>

      <div v-if="page === 0" class="workspace" data-file-drop-target>
        <aside>
          <div class="line">
            <strong class="grow">附近设备</strong
            ><button aria-label="刷新" title="刷新" @click="run('Refresh')">
              <RefreshCw /></button
            ><button
              aria-label="手动连接"
              title="手动连接"
              @click="connect = !connect"
            >
              <Plus />
            </button>
          </div>
          <form
            v-if="connect"
            @submit.prevent="
              run('Connect', direct).then((ok) => {
                if (ok) connect = false;
              })
            "
          >
            <input
              v-model="direct"
              placeholder="IP 或 IP:端口"
              required
            /><button>连接</button>
          </form>
          <div class="scroll">
            <button
              v-for="p in s.Peers"
              :key="p.Key"
              class="peer"
              :id="'peer-' + p.Key"
              data-file-drop-target
              :class="{ chosen: s.Target === p.Key }"
              :disabled="!p.Online"
              @click="run('Select', p.Key)"
            >
              <Monitor v-if="p.Online" /><WifiOff v-else /><span class="grow"
                >{{ p.Name
                }}<small>{{ p.Online ? p.Addr : "已离线" }}</small></span
              ><Check v-if="s.Target === p.Key" />
            </button>
            <p v-if="!s.Peers?.length" class="hint">
              未发现附近设备<br />请检查网络或手动连接
            </p>
          </div>
        </aside>
        <section class="panel">
          <div class="line">
            <button
              v-if="prefix"
              aria-label="返回上一级"
              @click="prefix = parentFolder(prefix)"
            >
              <ArrowLeft />
            </button>
            <h2 class="grow">{{ prefix || "待发送文件" }}</h2>
            <button @click="run('Pick', false)"><FilePlus2 />文件</button
            ><button @click="run('Pick', true)"><FolderPlus />文件夹</button>
            <div class="seg">
              <button
                aria-label="网格"
                :class="{ on: s.Config.View === 'grid' }"
                @click="apply('View', 'grid')"
              >
                <LayoutGrid /></button
              ><button
                aria-label="列表"
                :class="{ on: s.Config.View === 'list' }"
                @click="apply('View', 'list')"
              >
                <List />
              </button>
            </div>
          </div>
          <div v-if="rows.length" class="scroll">
            <div :class="s.Config.View">
              <div v-for="row in rows" :key="prefix + row.id" class="unit">
                <component
                  :is="row.folder ? 'button' : 'div'"
                  class="item"
                  :title="row.name"
                  @click="row.folder && (prefix += row.name + '/')"
                >
                  <span
                    class="art"
                    v-preview
                    :data-path="
                      !row.folder && /\.(png|jpe?g|webp)$/i.test(row.name)
                        ? row.id
                        : ''
                    "
                  >
                    <Folder v-if="row.folder" class="folder" /><img
                      v-else-if="previews[row.id]"
                      :src="previews[row.id]"
                      alt="" /><FileVideo
                      v-else-if="
                        /\.(mp4|mkv|mov)$/i.test(row.name)
                      " /><FileImage
                      v-else-if="
                        /\.(png|jpe?g|webp)$/i.test(row.name)
                      " /><FileText v-else
                  /></span>
                  <span class="grow">{{ row.name }}</span><small>{{
                    row.folder
                      ? row.items.length + " 个文件"
                      : size(sum(row.items))
                  }}</small>
                </component>
                <button
                  class="remove-item"
                  :aria-label="'移除 ' + row.name"
                  title="从发送清单移除"
                  @click="remove(row)"
                >
                  <X />
                </button>
              </div>
            </div>
          </div>
          <div v-else class="empty">
            <FileStack /><strong>拖放文件或文件夹到这里</strong
            ><small>也可以按 Ctrl+V 粘贴文件</small>
          </div>
          <footer>
            <div class="grow">
              {{
                target?.Online
                  ? target.Name + " · " + target.Addr
                  : s.Target
                    ? "设备已离线，请重新确认"
                    : "请选择接收设备"
              }}<small
                >待发送 {{ batch.length }} 个文件 ·
                {{ size(sum(batch)) }}</small
              >
            </div>
            <button
              class="primary"
              :disabled="!batch.length || !target?.Online"
              @click="
                run('Send', s.Target).then((ok) => {
                  if (ok) {
                    page = 1;
                    history = false;
                  }
                })
              "
            >
              <img class="send-mark" :src="logoMark" alt="" />确认发送
            </button>
          </footer>
        </section>
      </div>
      <section v-else-if="page === 1" class="panel transfers">
        <div class="line">
          <button :class="{ current: !history }" @click="history = false">
            进行中</button
          ><button :class="{ current: history }" @click="history = true">
            历史记录</button
          ><span class="grow" /><button
            v-if="history && s.History?.length"
            @click="
              ask('清空历史记录？磁盘文件会保留。', () => run('Clear', -1, ''))
            "
          >
            清空历史
          </button>
        </div>
        <div v-if="history" class="scroll">
          <div v-if="!s.History?.length" class="empty">
            <Clock3 />暂无传输记录
          </div>
          <div class="entry" v-for="(r, i) in s.History">
            <component
              :is="r.Direction === 'send' ? ArrowUpFromLine : ArrowDownToLine"
            /><span class="grow"
              >{{ r.Direction === "send" ? "发送至" : "接收自" }} {{ r.Peer
              }}<small
                >{{ new Date(r.When).toLocaleString() }} · {{ r.Count }} 个文件
                · {{ size(r.Total) }}
                <template v-if="r.Saved != null"
                  >· 成功 {{ r.Saved }}/{{ r.Count }}
                  <span v-if="r.Denied">· 未获准 {{ r.Denied }}</span></template
                ></small
              ></span
            >{{ r.Result
            }}<button aria-label="移除记录" @click="run('Clear', i, r.When)">
              <Trash2 />
            </button>
          </div>
        </div>
        <div v-else class="scroll">
          <div v-if="!groups.length" class="empty">
            <Inbox />暂无进行中的传输
          </div>
          <template v-for="g in groups" :key="g.name">
            <h3>{{ g.name }} · {{ g.items.length }}</h3>
            <article v-for="t in g.items" :key="t.ID">
              <div class="line">
                <component
                  :is="
                    t.Direction === 'send' ? ArrowUpFromLine : ArrowDownToLine
                  "
                />
                <strong class="grow"
                  >{{ t.Direction === "send" ? "发送至" : "接收自" }}
                  {{ t.Peer }}</strong
                >
                <button
                  v-if="s.Offer?.ID === t.ID"
                  @click="run('OpenOffer', t.ID)"
                >
                  查看请求
                </button>
                <span
                  >{{ t.Retry && g.name === "正在传输" ? "正在重发 · " : ""
                  }}{{ t.Result }}</span
                >
                <button v-if="g.name === '等待队列'" @click="dequeue(t)">
                  取消排队
                </button>
                <template v-else-if="g.name === '异常任务'">
                  <button
                    v-if="t.Retryable"
                    class="primary"
                    :disabled="pending.has(t.ID)"
                    @click="retry(t)"
                  >
                    一键重发
                  </button>
                  <button @click="run('DismissTask', t.ID)">关闭</button>
                </template>
                <button
                  v-else
                  @click="
                    ask('取消与 ' + t.Peer + ' 的传输？', () =>
                      run('Cancel', t.ID),
                    )
                  "
                >
                  取消
                </button>
              </div>
              <template v-if="g.name !== '等待队列'">
                <progress :value="percent(t)" max="100" />
                <div class="line">
                  <small class="grow"
                    >{{ percent(t) }}% · {{ size(t.Bytes) }} /
                    {{ size(t.Total) }} · 成功 {{ t.Saved }}/{{ t.Count }}
                    <span v-if="t.Denied">· 未获准 {{ t.Denied }}</span></small
                  >
                  <small v-if="t.Speed && now - t.Updated < 4000"
                    >{{ size(t.Speed) }}/s · 剩余约
                    {{ Math.ceil(t.Remaining / t.Speed) }} 秒</small
                  >
                </div>
                <small>{{ t.Message || t.File }}</small>
                <details v-if="t.Issues?.length">
                  <summary>异常明细 · {{ t.Issues.length }}</summary>
                  <div class="issue" v-for="item in t.Issues">
                    <strong>{{ item.Name }}</strong
                    ><small>{{ labels[item.State] }} · {{ item.Reason }}</small>
                  </div>
                  <button
                    v-if="t.Retryable"
                    :disabled="pending.has(t.ID)"
                    @click="retry(t)"
                  >
                    一键重发
                  </button>
                </details>
              </template>
            </article>
          </template>
        </div>
      </section>
      <div v-else class="workspace settings">
        <aside>
          <button
            v-for="(name, i) in categories"
            :class="{ chosen: i === cat }"
            @click="cat = i"
          >
            <component :is="categoriesIcons[i]" />{{ name }}
          </button>
        </aside>
        <section class="panel scroll">
          <h2>{{ categories[cat] }}</h2>
          <template v-for="k in ['Name', 'Dir', 'Port'] as const"
            ><div v-if="cat === { Name: 0, Dir: 2, Port: 3 }[k]" class="entry">
              <strong class="grow">{{
                { Name: "设备名称", Dir: "默认保存目录", Port: "监听端口" }[k]
              }}</strong><input
                v-if="k === 'Port'"
                v-model.number="draft.Port"
                type="number"
              /><input v-else v-model="draft[k]" /><button
                v-if="k === 'Dir'"
                @click="folder(false)"
              >
                浏览</button
              ><template v-if="draft[k] !== s.Config[k]"
                ><button @click="Object.assign(draft, { [k]: s.Config[k] })">
                  取消</button
                ><button class="primary" @click="apply(k, draft[k])">
                  应用
                </button></template
              >
            </div></template
          >
          <template v-if="cat === 0"
            ><label class="entry"
              >关闭主窗口时<select
                v-model="draft.Exit"
                @change="apply('Exit', draft.Exit)"
              >
                <option :value="false">隐藏到系统托盘</option>
                <option :value="true">退出程序</option>
              </select></label
            >
            <label class="entry"
              >外观<select
                v-model="draft.Theme"
                @change="apply('Theme', draft.Theme)"
              >
                <option value="system">跟随系统</option>
                <option value="light">浅色</option>
                <option value="dark">深色</option>
              </select></label
            >
            <p>隐藏 5 分钟后释放主窗口，后台继续接收请求。</p></template
          >
          <template v-if="cat === 1"
            ><label class="entry"
              >清单视图<select
                :value="s.Config.View"
                @change="
                  apply('View', ($event.target as HTMLSelectElement).value)
                "
              >
                <option value="grid">缩略图网格</option>
                <option value="list">图文列表</option>
              </select></label
            >
            <label class="entry"
              >自动设置并发上限<input
                type="checkbox"
                :checked="!s.Config.Limit"
                @change="apply('Limit', s.Config.Limit ? 0 : 4)"
            /></label>
            <label v-if="s.Config.Limit" class="entry"
              >同时发送文件上限（1–32）<input
                type="number"
                min="1"
                max="32"
                step="1"
                required
                :value="s.Config.Limit"
                @change="changeLimit($event)"
            /></label>
            <p>从下一批开始生效，实际并发数由核心自动调整。</p></template
          >
          <template v-if="cat === 2"
            ><label class="entry"
              >文件重名时<select
                v-model="draft.Policy"
                @change="apply('Policy', draft.Policy)"
              >
                <option value="rename">自动重命名</option>
                <option value="skip">跳过</option>
                <option value="overwrite">覆盖</option>
              </select></label
            >
            <label class="entry"
              >接收提醒<select
                v-model="draft.Notify"
                @change="apply('Notify', draft.Notify)"
              >
                <option value="both">系统通知和接收弹窗</option>
                <option value="popup">仅接收弹窗</option>
                <option value="toast">仅系统通知</option>
              </select></label
            ></template
          >
          <p v-if="cat === 3">自动发现局域网设备 · HTTPS</p>
          <template v-if="cat === 4"
            ><h2>
              <span class="logo"><img :src="logoMark" alt="" /></span> MiniSend
            </h2>
            <p>Windows 桌面预览版 · LocalSend v2</p>
            <small>github.com/easonlee2004/minisend</small></template
          >
        </section>
      </div>
    </template>
    <div
      class="shade"
      v-if="confirmAction"
      @keydown.esc="confirmAction = undefined"
    >
      <article role="dialog" aria-modal="true">
        <h2>{{ confirmAction.text }}</h2>
        <footer>
          <button
            @click="confirmAction = undefined"
            :ref="(el) => (el as HTMLButtonElement)?.focus()"
          >
            返回
          </button>
          <button
            v-if="confirmAction.other"
            @click="
              confirmAction.other();
              confirmAction = undefined;
            "
          >
            {{ confirmAction.otherLabel }}</button><button
            class="primary"
            @click="
              confirmAction.action();
              confirmAction = undefined;
            "
          >
            {{ confirmAction.label || "确认" }}
          </button>
        </footer>
      </article>
    </div>
  </main>
</template>
