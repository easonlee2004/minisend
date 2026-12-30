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
import mobile.Shipment
import org.json.JSONArray
import java.util.UUID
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
    var checklistPath by mutableStateOf("")
    val tasks = mutableStateMapOf<String,Task>()
    val history = mutableStateListOf<String>()
    private var server: Node? = null
    private var host: Job? = null
    private data class Outgoing(val peer:Peer, val files:List<Source>, var shipment:Shipment?=null,
        var previous:Task?=null, var includeUnknown:Boolean=false)
    private val batches=mutableMapOf<String,Outgoing>()
    private val historyIds=mutableListOf<String>()
    private var sequence=0L
    @Volatile private var cancelledWire=""
    private var attempt=""
    private var running=""
    var limit by mutableIntStateOf(prefs.getInt("limit",0).takeIf { it in 0..32 } ?: 0)
        private set
    fun setConcurrency(value:Int) {
        require(value in 0..32)
        limit=value
        prefs.edit().putInt("limit",value).apply()
    }
    private var generation = 0
    private var restarting = false
    private val main = Handler(Looper.getMainLooper())
    private val localCancels = mutableSetOf<String>()
    val active get() = tasks.values.filterNot { it.ended }
    val canSend get() = selected != null && files.isNotEmpty() && server!=null && !restarting
    var loading by mutableIntStateOf(0)
    val staging = File(service.cacheDir, "receive").apply { mkdirs() }

    init {
        val records = org.json.JSONArray(prefs.getString("history","[]"))
        repeat(records.length()) { history.add(records.getString(it));historyIds.add("") }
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
    fun clearDevices() {
        networkEpoch++
        peers.clear()
        selected=null
        invalidateOffline()
    }

    private fun invalidateOffline() {
        val online=peers.values.map { it.pin }.toSet()
        tasks.values.filter { it.queued }.forEach { t ->
            val b=batches[t.id] ?: return@forEach
            if(b.peer.pin in online)return@forEach
            val why="目标离线或身份已变化，请重新确认"
            val original=b.previous ?: t.copy(issues=b.files.map { Issue(it.path,"unsent",why) })
            b.previous=null
            finish(original.copy(ended=false,order=0,retryable=true,reason=why),"目标离线",false)
        }
    }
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
                invalidateOffline()
                if (choose) selected=found
            } catch (e: Exception) {
                if (node == server && epoch == networkEpoch && (choose || peers[endpoint]?.pin == pin)) {
                    peers.remove(endpoint)
                    invalidateOffline()
                    if (selected?.address == endpoint) { selected=null; message="目标离线，请重新选择" }
                    else if (choose) message="无法连接，请检查 IP 和端口"
                }
            } finally { probing.remove(endpoint) }
        }
    }

    fun clearHistory() {
        history.clear()
        historyIds.clear()
        saveHistory()
    }

    private fun saveHistory() {
        prefs.edit().putString("history",org.json.JSONArray(history.toList()).toString()).apply()
    }

    private fun finish(t: Task, result: String, auto: Boolean) {
        if (tasks[t.id]?.ended == true) return
        tasks[t.id]=t.copy(state=result,ended=true,automatic=auto,retry=false,speed=0,file="")
        val old=historyIds.indexOf(t.id)
        if(old>=0) { history.removeAt(old);historyIds.removeAt(old) }
        historyIds.add(0,t.id)
        localCancels.remove(t.id)
        val date = java.text.DateFormat.getDateTimeInstance().format(java.util.Date())
        val summary = when {
            result.startsWith("发送失败 · ") -> "发送失败"
            t.reason.isNotEmpty() && result == t.reason -> "传输失败"
            else -> result
        }
        history.add(0, (if (t.send) "发送到 " else "接收自 ") + t.peer + " · " + summary +
            "\n$date · " + "成功 ${t.saved}/${t.count} · " + formatSize(t.total) +
            if(t.denied>0)" · 未获准 ${t.denied}" else "")
        saveHistory()
        if (!t.retryable || auto) batches.remove(t.id)
        if (auto) scope.launch { delay(3000); dismiss(t.id) }
    }

    private fun event(e: JSONObject) {
        val kind=e.getString("Kind")
        val wire=e.getString("Task")
        val sending=e.optString("Direction")=="send"
        if(sending && (wire!=attempt || running.isEmpty()))return
        val id=if(sending) running else wire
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
        val current=tasks[id] ?: return
        val task=e.optJSONObject("Report")?.takeIf { !sending && it.optInt("Count")+it.optInt("Denied")>0 }
            ?.let { current.withReport(it) } ?: current
        if (task.ended || task.queued) return
        // A send is settled only by Shipment.run, never by the wire summary.
        if(sending && kind !in listOf("waiting","granted","progress","sending"))return
        when(kind) {
            "waiting" -> tasks[id]=task.copy(state="等待对方确认")
            "granted" -> tasks[id]=task.grant(e.getInt("Count"),e.getLong("Total"))
            "progress" -> tasks[id]=task.advance(e.getLong("Unique"),e.getInt("Saved"),e.getDouble("Speed").toLong(),
                e.getLong("Total")-e.getLong("Bytes"),android.os.SystemClock.elapsedRealtime())
            "sending","receiving" -> tasks[id]=task.copy(file=name)
            "error" -> tasks[id]=task.copy(reason=name)
            "completed" -> finish(task,"已完成",true)
            "timeout" -> finish(task,"传输超时",false)
            "failed" -> if (!task.send) finish(task,task.reason.ifBlank { "传输失败" },false)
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
            tasks[request.id]=Task(request.id,false,request.peer,request.files.size,request.files.sumOf { it.second.size },"准备接收")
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
                    }
                }
            } catch (e: Exception) { message="添加失败 · "+e.message }
            finally { loading-- }
        }
    }

    fun send() {
        val target=selected ?: return
        if (!canSend || loading>0) return
        val batch=files.toList()
        val id=UUID.randomUUID().toString()
        batches[id]=Outgoing(target,batch)
        tasks[id]=Task(id,true,target.name,batch.size,batch.sumOf { it.size.coerceAtLeast(0) },"").enqueue(++sequence)
        files.clear()
        checklistPath=""
        page=1
        historyTab=false
        checklist=false
        pump()
    }

    fun dismiss(id:String) {
        if(tasks[id]?.ended!=true)return
        tasks.remove(id)
        batches.remove(id)
    }

    fun retry(id:String,includeUnknown:Boolean) {
        val t=tasks[id] ?: return
        val batch=batches[id] ?: return
        if(!t.ended || !t.retryable || !includeUnknown && !t.knownRetry)return
        if(server==null || restarting){message="服务尚未就绪";return}
        batch.previous=t
        batch.includeUnknown=includeUnknown
        tasks[id]=t.enqueue(++sequence)
        pump()
    }

    fun dequeue(id:String,restore:Boolean) {
        val batch=batches[id] ?: return
        if(tasks[id]?.queued!=true){message="任务已离开等待队列";return}
        batch.previous?.let { tasks[id]=it;batch.previous=null;return }
        tasks.remove(id)
        batches.remove(id)
        if(!restore)return
        val used=files.map { it.path.substringBefore('/') }.toMutableSet()
        batch.files.groupBy { it.path.substringBefore('/') }.forEach { (root,items) ->
            val next=uniquePath(root,used)
            used.add(next)
            items.forEach { files.add(it.copy(path=next+it.path.removePrefix(root))) }
        }
    }

    private fun pump() {
        val node=server ?: return
        if(running.isNotEmpty() || !scope.isActive)return
        val t=tasks.values.filter { it.queued }.minByOrNull { it.order }?.begin() ?: return
        val batch=batches.getValue(t.id)
        val target=peers.values.firstOrNull { it.pin==batch.peer.pin } ?: batch.peer
        val cap=limit.toLong()
        val wire=UUID.randomUUID().toString()
        running=t.id
        attempt=wire
        tasks[t.id]=t
        val previous=batch.previous
        batch.previous=null
        scope.launch {
            try {
                val report=withContext(Dispatchers.IO) {
                    val dir=File(service.cacheDir,wire)
                    check(dir.mkdir())
                    try {
                        val shipment=batch.shipment ?: Mobile.newShipment(JSONArray(batch.files.map {
                            JSONObject().put("Name",it.path).put("Size",it.size)
                        }).toString()).also { batch.shipment=it }
                        val result=shipment.run(node,wire,target.address,target.pin,cap,batch.includeUnknown) { index ->
                            fun checkStage() {
                                ensureActive()
                                if(cancelledWire==wire) {
                                    node.cancelSend(wire)
                                    throw CancellationException("已取消")
                                }
                            }
                            checkStage()
                            service.contentResolver.stage(batch.files[index.toInt()],dir,::checkStage)
                        }
                        JSONObject(result)
                    } finally { dir.deleteRecursively() }
                }
                val final=t.withReport(report)
                val result=report.getString("Status")
                if(final.reason.contains("目标离线") && peers[target.address]==target){
                    peers.remove(target.address)
                    invalidateOffline()
                    if(selected==target)selected=null
                }
                finish(final,result,result=="已完成" || result=="已跳过" ||
                    result=="已取消" && !final.unknown && !t.retry)
            } catch(e:CancellationException) {
                throw e
            } catch(e:Exception) {
                finish(previous ?: t.copy(reason=e.message.orEmpty(),retryable=true,
                    issues=batch.files.map { Issue(it.path,"unsent","无法准备文件") }),"发送失败",false)
            } finally {
                running=""
                attempt=""
                pump()
            }
        }
    }

    fun cancel(task: Task) {
        if(task.ended || task.queued)return
        localCancels.add(task.id)
        if(task.send) {
            if(task.id==running){
                cancelledWire=attempt
                server?.cancelSend(attempt)
            }
        } else scope.launch(Dispatchers.IO) { server?.cancelReceive(task.id) }
    }
}

private fun Task.withReport(report:JSONObject):Task {
    val list=report.optJSONArray("Issues") ?: JSONArray()
    return copy(saved=report.getInt("Saved"),denied=report.getInt("Denied"),
        count=report.getInt("Count"),total=report.getLong("Total"),
        bytes=if(send)report.getLong("Bytes") else bytes,
        retryable=send && report.getBoolean("Retryable"),granted=report.getBoolean("Granted"),
        reason=report.optString("Message").ifEmpty { reason },issues=List(list.length()){
            val item=list.getJSONObject(it)
            Issue(item.getString("Name"),item.getString("State"),item.getString("Reason"))
        })
}

internal fun formatSize(n: Long): String = when {
    n < 0 -> "未知大小"
    n < 1024 -> "$n B"
    n < 1048576 -> "%.1f KB".format(n/1024.0)
    n < 1073741824 -> "%.1f MB".format(n/1048576.0)
    else -> "%.2f GB".format(n/1073741824.0)
}
