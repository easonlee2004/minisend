package com.github.easonlee.minisend

import android.app.*
import android.content.Context
import android.content.Intent
import android.net.ConnectivityManager
import android.net.Uri
import android.net.Network
import android.net.wifi.WifiManager
import android.os.Handler
import android.os.Looper
import androidx.compose.runtime.*
import kotlinx.coroutines.*
import mobile.Mobile
import mobile.Node
import org.json.JSONObject
import java.io.File
import java.net.NetworkInterface

internal fun multicastIndices() = NetworkInterface.getNetworkInterfaces().toList()
    .filter { it.isUp && !it.isLoopback && it.supportsMulticast() && it.index > 0 }
    .joinToString(" ") { it.index.toString() }

class TransferService : Service() {
    companion object {
        internal var instance by mutableStateOf<TransferModel?>(null)
        internal var visible by mutableStateOf(false)
    }

    private val manager by lazy { getSystemService(NotificationManager::class.java) }
    private val net by lazy { getSystemService(ConnectivityManager::class.java) }
    private val main = Handler(Looper.getMainLooper())
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val model by lazy { TransferModel(this, scope) }
    private var wifi: WifiManager.MulticastLock? = null
    private var last: Network? = null
    private val callback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            scope.launch {
                if (last != null && last != network) model.networkChanged()
                last = network
            }
        }
        override fun onLost(network: Network) {
            scope.launch { if (last == network) model.clearDevices() }
        }
    }

    private fun notice(channel: String, title: String, body: String) =
        Notification.Builder(this, channel)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentTitle(title).setContentText(body)
            .setContentIntent(PendingIntent.getActivity(this, 0,
                Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP),
                PendingIntent.FLAG_IMMUTABLE))

    fun listening(text: String) {
        startForeground(1, notice("listen", "MiniSend", text).setOngoing(true).build())
    }

    internal fun notifyRequest() {
        val offer = model.offer
        if (offer == null || visible) {
            manager.cancel(2)
            return
        }
        if (!manager.areNotificationsEnabled()) return
        val intent = Intent(this, TransferService::class.java).setAction(offer.id)
        val reject = PendingIntent.getService(this, 0, intent, PendingIntent.FLAG_IMMUTABLE)
        val n = notice("incoming", "收到文件请求", offer.peer + " · " + offer.files.size + " 个文件")
        n.addAction(Notification.Action.Builder(null as android.graphics.drawable.Icon?, "查看详情",
            n.build().contentIntent).build())
        n.addAction(Notification.Action.Builder(null as android.graphics.drawable.Icon?, "拒绝", reject).build())
        manager.notify(2, n.setOnlyAlertOnce(true).build())
    }

    override fun onCreate() {
        super.onCreate()
        manager.createNotificationChannel(NotificationChannel("listen", "后台监听", NotificationManager.IMPORTANCE_LOW))
        manager.createNotificationChannel(NotificationChannel("incoming", "文件请求", NotificationManager.IMPORTANCE_HIGH))
        listening("正在启动…")
        wifi = applicationContext.getSystemService(WifiManager::class.java)?.createMulticastLock("MiniSend")
        runCatching { wifi?.acquire() }
        net.registerDefaultNetworkCallback(callback)
        instance = model
        model.start()
    }

    override fun onBind(intent: Intent?) = null
    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        intent?.action?.let { if (it == model.offer?.id) model.answer(false) }
        return START_STICKY
    }
    override fun onDestroy() {
        instance = null
        manager.cancel(2)
        net.unregisterNetworkCallback(callback)
        wifi?.let { if (it.isHeld) it.release() }
        scope.cancel()
        super.onDestroy()
    }
}

internal data class Peer(val address: String, val name: String, val pin: String, val type:String)
internal data class Offer(val id: String, val peer: String, val files: List<Pair<String,Source>>, val silent: Boolean)
internal data class Task(val id: String, val send: Boolean, val peer: String, val count: Int,
    val total: Long, val state: String, val bytes: Long = 0, val ms: Long = 0,
    val file: String = "", val ended: Boolean = false, val reason: String = "")

internal class TransferModel(val service: TransferService, val scope: CoroutineScope) {
    val prefs = service.getSharedPreferences("minisend", Context.MODE_PRIVATE)
    var alias by mutableStateOf(prefs.getString("name", "MiniSend Android")!!)
    var port by mutableIntStateOf(prefs.getInt("port", 53317))
    var tree by mutableStateOf(prefs.getString("tree","")!!)
    var policy by mutableIntStateOf(prefs.getInt("policy",0))
    var grid by mutableStateOf(prefs.getBoolean("grid",false))
    var theme by mutableIntStateOf(prefs.getInt("theme",0))
    var page by mutableIntStateOf(0)
    var checklist by mutableStateOf(false)
    var historyTab by mutableStateOf(false)
    var status by mutableStateOf("正在启动…")
    var message by mutableStateOf("")
    var offer by mutableStateOf<Offer?>(null)
    var notifications by mutableStateOf(service.getSystemService(NotificationManager::class.java).areNotificationsEnabled())
    var selected by mutableStateOf<Peer?>(null)
    val peers = mutableStateMapOf<String,Peer>()
    val files = mutableStateListOf<Source>()
    val checked = mutableStateMapOf<Source,Boolean>()
    val tasks = mutableStateMapOf<String,Task>()
    val history = mutableStateListOf<String>()
    private var server: Node? = null
    private var host: Job? = null
    private var outgoing: Job? = null
    private var generation = 0
    private var restarting = false
    private val main = Handler(Looper.getMainLooper())
    private val localCancels = mutableSetOf<String>()
    val active get() = tasks.values.filterNot { it.ended }
    val canSend get() = selected != null && checked.isNotEmpty() && active.none { it.send } && !restarting
    var loading by mutableIntStateOf(0)
    val staging = File(service.cacheDir, "receive").apply { mkdirs() }

    init {
        val records = org.json.JSONArray(prefs.getString("history","[]"))
        repeat(records.length()) { history.add(records.getString(it)) }
    }

    fun start() {
        if (restarting) return
        restarting = true
        val gen = ++generation
        val old = host
        server = null
        clearDevices()
        host = scope.launch {
            old?.cancelAndJoin()
            try {
                withContext(Dispatchers.IO) {
                    val node = Mobile.startNamed(service.noBackupFilesDir.path,
                        File(service.noBackupFilesDir,"incoming").path, alias, port.toLong()) { json ->
                        main.post { if (scope.isActive && gen == generation) event(JSONObject(json)) }
                    }
                    try {
                        withContext(Dispatchers.Main) {
                            server = node
                            prefs.edit().putString("name", alias).putInt("port", port).apply()
                            status = "可接收 · $port"
                            service.listening(status)
                            restarting = false
                        }
                        launch(Dispatchers.IO) {
                            try { node.discover(multicastIndices()) }
                            catch (e: Exception) { withContext(Dispatchers.Main) { message = "自动发现不可用，可手动连接" } }
                        }
                        awaitCancellation()
                    } finally { node.close() }
                }
            } catch (e: CancellationException) { throw e }
            catch (e: Exception) {
                status = "监听失败 · " + e.message
                service.listening(status)
                restarting = false
                if (alias != prefs.getString("name","MiniSend Android") || port != prefs.getInt("port",53317)) {
                    alias = prefs.getString("name","MiniSend Android")!!
                    port = prefs.getInt("port",53317)
                    message = "新配置不可用，已恢复原配置"
                    scope.launch { yield(); start() }
                }
            }
        }
        scope.launch {
            while (gen == generation) {
                delay(7000)
                if (gen != generation) break
                peers.values.toList().forEach { probe(it.address,it.pin,false) }
            }
        }
    }

    fun reconfigure(name: String, number: Int) {
        if (active.isNotEmpty() || offer != null || restarting) { message="请在任务结束后修改"; return }
        alias=name
        port=number
        start()
    }

    private var networkEpoch = 0
    fun clearDevices() { networkEpoch++; peers.clear(); selected=null }
    fun networkChanged() {
        clearDevices()
        val epoch = networkEpoch
        scope.launch {
            while (epoch == networkEpoch && (active.isNotEmpty() || offer != null || restarting)) delay(1000)
            if (epoch == networkEpoch) start()
        }
    }

    private val probing = mutableSetOf<String>()
    fun probe(addr: String, pin: String = "", choose: Boolean = true) {
        val node = server ?: return
        val endpoint = addr.trim().replace('：',':').replace('。','.').replace('．','.').let {
            if (':' in it) it else "$it:53317"
        }
        val epoch = networkEpoch
        if ((!choose && probing.size >= 32) || !probing.add(endpoint)) return
        scope.launch {
            try {
                val d = withContext(Dispatchers.IO) { JSONObject(node.probe(endpoint,pin)) }
                if (node != server || epoch != networkEpoch) return@launch
                val found = Peer(endpoint,d.getString("alias"),d.getString("fingerprint"),d.optString("deviceType"))
                if (selected?.address == endpoint && selected?.pin != found.pin) selected=null
                peers[endpoint] = found
                if (choose) selected=found
            } catch (e: Exception) {
                if (node == server && epoch == networkEpoch && (choose || peers[endpoint]?.pin == pin)) {
                    peers.remove(endpoint)
                    if (selected?.address == endpoint) { selected=null; message="目标离线，请重新选择" }
                    else if (choose) message="无法连接，请检查 IP 和端口"
                }
            } finally { probing.remove(endpoint) }
        }
    }

    fun saveHistory() {
        prefs.edit().putString("history",org.json.JSONArray(history.toList()).toString()).apply()
    }

    private fun finish(t: Task, result: String, auto: Boolean) {
        if (tasks[t.id]?.ended == true) return
        tasks[t.id]=t.copy(state=result, ended=true)
        localCancels.remove(t.id)
        val date = java.text.DateFormat.getDateTimeInstance().format(java.util.Date())
        val summary = when {
            result.startsWith("发送失败 · ") -> "发送失败"
            t.reason.isNotEmpty() && result == t.reason -> "传输失败"
            else -> result
        }
        history.add(0, (if (t.send) "发送到 " else "接收自 ") + t.peer + " · " + summary +
            "\n$date · " + t.count + " 个文件 · " + formatSize(t.total))
        saveHistory()
        if (auto) scope.launch { delay(3000); tasks.remove(t.id) }
    }

    private fun event(e: JSONObject) {
        val kind=e.getString("Kind")
        val id=e.getString("Task")
        val name=e.getString("Name")
        val peer=e.getString("Peer")
        if (kind=="device") {
            if (peers.size<32 && peer !in peers && e.getString("Pin").isNotEmpty())
                probe(peer,e.getString("Pin"),false)
            return
        }
        if (kind=="serverError") { status=name; return }
        if (kind=="request") {
            val list=e.getJSONArray("Files")
            val offered=List(list.length()) {
                val f=list.getJSONObject(it)
                f.getString("id") to Source(Uri.EMPTY, f.getString("fileName"),f.getLong("size"))
            }
            notifications=service.getSystemService(NotificationManager::class.java).areNotificationsEnabled()
            offer=Offer(id,peer,offered,!TransferService.visible && !notifications)
            service.notifyRequest()
            return
        }
        if (offer?.id==id && kind in listOf("timeout","cancelled","failed")) {
            val pending=offer!!
            offer=null
            service.notifyRequest()
            if (pending.silent && !TransferService.visible) return
            if (kind=="timeout") finish(Task(id,false,pending.peer,pending.files.size,
                pending.files.sumOf { it.second.size },""),"请求超时",false)
            return
        }
        val task=tasks[id] ?: return
        if (task.ended) return
        when(kind) {
            "granted" -> tasks[id]=task.copy(count=e.getInt("Count"),total=e.getLong("Total"),state=if(task.send)"发送中" else "接收中")
            "progress" -> tasks[id]=task.copy(bytes=e.getLong("Bytes"),ms=e.getLong("Millis"))
            "sending","receiving" -> tasks[id]=task.copy(file=name)
            "error" -> tasks[id]=task.copy(reason=name)
            "completed" -> finish(task,"已完成",true)
            "timeout" -> finish(task,"传输超时",false)
            "failed" -> if (!task.send) finish(task,if(e.optInt("Count")>0)"部分完成" else task.reason.ifBlank { "传输失败" },false)
            "partial" -> finish(task,"部分完成",false)
            "skipped" -> finish(task,"已跳过",true)
            "cancelled" -> if (!task.send) {
                val local=e.optString("Origin")=="local" || id in localCancels
                finish(task,when {
                    local -> "已取消"
                    e.optString("Origin")=="remote" -> "对方已取消"
                    task.reason.isNotBlank() -> task.reason
                    else -> "传输中断"
                },local)
            }
        }
    }

    fun answer(accept: Boolean, ids: Set<String> = emptySet(), dir: String=tree, conflict: Int=policy) {
        val request=offer ?: return
        val node=server ?: return
        if (accept) {
            val list=request.files.filter { it.first in ids }
            if (list.isEmpty() || !node.accept(request.id,org.json.JSONArray(ids.toList()).toString(),
                    staging.path,Inbox(service,dir,conflict))) return
            tasks[request.id]=Task(request.id,false,request.peer,list.size,list.sumOf { it.second.size },"准备接收")
        } else node.reply(request.id,false)
        offer=null
        service.notifyRequest()
    }

    fun add(uris: List<Uri>, directory: Boolean=false) {
        if (uris.isEmpty()) { message="没有可用文件"; return }
        loading++
        scope.launch {
            try {
                val batches=withContext(Dispatchers.IO) { uris.map { service.contentResolver.scan(it,directory) } }
                val roots=files.map { it.path.substringBefore('/') }.toMutableSet()
                for (batch in batches) {
                    val root=uniquePath(batch.first().path.substringBefore('/'),roots)
                    roots.add(root)
                    for (item in batch) {
                        val path=if(directory) root+"/"+item.path.substringAfter('/') else root
                        val added=item.copy(path=path)
                        files.add(added)
                        checked[added]=true
                    }
                }
            } catch (e: Exception) { message="添加失败 · "+e.message }
            finally { loading-- }
        }
    }

    fun send() {
        val node=server ?: return
        val target=selected ?: return
        if (!canSend || loading>0) return
        val batch=files.filter { it in checked }
        val id=java.util.UUID.randomUUID().toString()
        val task=Task(id,true,target.name,batch.size,batch.sumOf { it.size.coerceAtLeast(0) },"准备发送")
        tasks[id]=task
        page=1
        historyTab=false
        checklist=false
        outgoing=scope.launch {
            try {
                withContext(Dispatchers.IO) { node.probe(target.address,target.pin) }
            } catch (e: Exception) {
                if (selected==target) selected=null
                peers.remove(target.address)
                finish(task,if(isActive)"目标离线或身份已改变" else "已取消",!isActive)
                return@launch
            }
            try {
                withContext(Dispatchers.IO) {
                    val dir=File(service.cacheDir,id)
                    check(dir.mkdir())
                    try {

                        for (file in batch) {
                            val tmp=File(dir,file.path)
                            check(tmp.canonicalPath.startsWith(dir.canonicalPath+"/"))
                            tmp.parentFile?.mkdirs()
                            check(tmp.createNewFile())
                            checkNotNull(service.contentResolver.openInputStream(file.uri)).use { input ->
                                tmp.outputStream().use { out ->
                                    val buf=ByteArray(65536)
                                    while (true) {
                                        ensureActive()
                                        val n=input.read(buf)
                                        if (n<0) break
                                        out.write(buf,0,n)
                                    }
                                }
                            }
                            if (file.size>=0) check(file.size==tmp.length()) { "文件已变化" }

                        }
                        withContext(Dispatchers.Main) { tasks[id]=task.copy(state="等待对方接收") }
                        ensureActive()
                        node.sendBatch(id,target.address,target.pin,org.json.JSONArray(dir.listFiles()!!.map { it.path }).toString())
                    } finally { dir.deleteRecursively() }
                }
            } catch (e: Exception) {
                val local=id in localCancels || !isActive
                finish(tasks[id] ?: task,when {
                    local -> "已取消"
                    e.message?.contains("403")==true -> "对方拒绝或授权失效"
                    e.message?.contains("409")==true -> "对方忙或传输中断"
                    else -> "发送失败 · "+e.message
                },local)
            }
        }
    }

    fun cancel(task: Task) {
        localCancels.add(task.id)
        if (task.send) {
            outgoing?.cancel()
            server?.cancelSend(task.id)
        } else scope.launch(Dispatchers.IO) { server?.cancelReceive(task.id) }
    }
}

internal fun formatSize(n: Long): String = when {
    n < 0 -> "未知大小"
    n < 1024 -> "$n B"
    n < 1048576 -> "%.1f KB".format(n/1024.0)
    n < 1073741824 -> "%.1f MB".format(n/1048576.0)
    else -> "%.2f GB".format(n/1073741824.0)
}
