package com.github.easonlee.minisend

import android.app.Application
import android.net.Uri
import android.net.wifi.WifiManager
import android.os.Handler
import android.os.Looper
import android.provider.OpenableColumns
import androidx.compose.runtime.*
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.*
import mobile.Mobile
import mobile.Node
import org.json.JSONObject
import java.io.File
import java.net.NetworkInterface
import java.util.UUID

internal fun multicastIndices() = NetworkInterface.getNetworkInterfaces().toList()
    .filter { it.isUp && !it.isLoopback && it.supportsMulticast() && it.index > 0 }
    .joinToString(" ") { it.index.toString() }

class TransferModel(private val app: Application) : AndroidViewModel(app) {
    private val main = Handler(Looper.getMainLooper())
    private var node: Node? = null
    private var lock: WifiManager.MulticastLock? = null
    private var starting = false
    private var pin = ""
    private var source: Uri? = null
    private var sendId = ""
    private var job: Job? = null
    var ready by mutableStateOf(false)
    var status by mutableStateOf("需要局域网权限才能收发文件")
    var discovery by mutableStateOf("正在查找局域网设备…")
    val peers = mutableStateMapOf<String, Pair<String, String>>()
    var target by mutableStateOf("")
    var fileName by mutableStateOf<String?>(null)
    var sending by mutableStateOf("等待发送")
    var receiving by mutableStateOf("等待请求")
    var busy by mutableStateOf(false)
    var receiveId by mutableStateOf("")
    var offer by mutableStateOf<String?>(null)

    fun start() {
        if (starting || ready) return
        starting = true
        status = "正在启动…"
        viewModelScope.launch {
            try {
                withContext(Dispatchers.IO + NonCancellable) {
                    val server = Mobile.start(app.noBackupFilesDir.path,
                        File(app.noBackupFilesDir, "incoming").path, 53317) { data ->
                        main.post { event(JSONObject(data)) }
                    }
                    synchronized(this@TransferModel) {
                        if (closed) server.close() else node = server
                    }
                }
                val server = node ?: return@launch
                ready = true
                status = "MiniSend Android · HTTPS 53317"
                try {
                    lock = app.getSystemService(WifiManager::class.java)?.createMulticastLock("MiniSend")
                    lock?.acquire()
                    withContext(Dispatchers.IO) { server.discover(multicastIndices()) }
                } catch (e: Exception) {
                    discovery = "自动发现不可用，可直接输入 IP · " + e.message
                }
            } catch (e: Exception) {
                status = "启动失败 · " + e.message
            } finally {
                starting = false
            }
        }
    }

    private var closed = false
    @Synchronized override fun onCleared() {
        closed = true
        lock?.let { if (it.isHeld) it.release() }
        val server = node
        Thread { server?.close() }.start()
    }

    fun destination(addr: String, fingerprint: String) {
        target = addr
        pin = fingerprint
    }

    private fun event(e: JSONObject) {
        val id = e.getString("Task")
        val kind = e.getString("Kind")
        val peer = e.getString("Peer")
        val name = e.getString("Name")
        when (kind) {
            "device" -> {
                if (peers.size < 32 || peer in peers) peers[peer] = name to e.getString("Pin")
                discovery = "选择对端或输入 IP"
                return
            }
            "serverError" -> { status = name; return }
        }
        val size = e.getLong("Total")
        val text = when (kind) {
            "progress" -> e.getLong("Bytes").toString() + " / $size 字节"
            "request" -> {
                offer = id
                val files = e.getJSONArray("Files")
                val first = files.getJSONObject(0).getString("fileName")
                "$peer 请求发送 $first 等 " + files.length() + " 项，共 $size 字节"
            }
            "waiting" -> "等待对方确认"
            "granted" -> "已接受"
            "completed" -> "已完成"
            "cancelled" -> "已取消"
            "failed" -> "传输失败"
            "timeout" -> "已超时"
            else -> "$kind $name"
        }
        if (e.getString("Direction") == "send") {
            if (id == sendId) sending = text
        } else {
            receiving = text
            if (kind in listOf("cancelled", "completed", "failed", "timeout")) {
                offer = null
                receiveId = ""
            } else receiveId = id
        }
    }

    fun reply(accept: Boolean) {
        offer?.let { node?.reply(it, accept) }
        offer = null
    }

    fun cancelReceive() {
        val task = receiveId
        viewModelScope.launch(Dispatchers.IO) { node?.cancelReceive(task) }
    }

    fun select(uri: Uri) {
        source = null
        fileName = null
        viewModelScope.launch {
            try {
                val name = withContext(Dispatchers.IO) {
                    app.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)
                        ?.use { if (it.moveToFirst()) it.getString(0) else null } ?: "file.bin"
                }
                require(name.isNotBlank() && name != "." && name != ".." && '/' !in name && '\\' !in name)
                source = uri
                fileName = name
                sending = "等待发送"
            } catch (e: Exception) { sending = "无法读取文件 · " + e.message }
        }
    }

    fun send() {
        val uri = source ?: return
        val name = fileName ?: return
        val server = node ?: return
        // Avoid modifying the IME's composing region while the user is typing.
        val endpoint = target.trim().replace('：', ':').replace('。', '.').replace('．', '.')
        val addr = if (':' in endpoint) endpoint else "$endpoint:53317"
        val task = UUID.randomUUID().toString()
        sendId = task
        busy = true
        sending = "准备文件…"
        job = viewModelScope.launch {
            try {
                withContext(Dispatchers.IO) {
                    val dir = File(app.cacheDir, task)
                    check(dir.mkdir())
                    try {
                        val file = File(dir, name)
                        checkNotNull(app.contentResolver.openInputStream(uri)).use { input ->
                            file.outputStream().use { out ->
                                val buf = ByteArray(65536)
                                while (true) {
                                    ensureActive()
                                    val count = input.read(buf)
                                    if (count < 0) break
                                    out.write(buf, 0, count)
                                }
                            }
                        }
                        ensureActive()
                        server.send(task, addr, pin, file.path)
                    } finally { dir.deleteRecursively() }
                }
            } catch (e: Exception) {
                sending = if (isActive) "发送失败 · " + e.message else "已取消"
            } finally {
                sendId = ""
                busy = false
            }
        }
    }

    fun cancelSend() {
        job?.cancel()
        node?.cancelSend(sendId)
    }
}
