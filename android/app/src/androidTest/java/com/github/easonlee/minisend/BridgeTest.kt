package com.github.easonlee.minisend

import androidx.test.platform.app.InstrumentationRegistry
import mobile.Mobile
import mobile.Node
import org.json.JSONObject
import org.junit.*
import java.io.File
import java.security.MessageDigest
import java.util.UUID
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

class BridgeTest {
    private val context = InstrumentationRegistry.getInstrumentation().targetContext
    private val root = File(context.cacheDir, UUID.randomUUID().toString())
    private val inbox = File(root, "inbox")
    private val events = LinkedBlockingQueue<JSONObject>()
    private lateinit var server: Node

    @Test fun selectiveBatchWithNestedSource() {
        val directory = File(root,"旅行").apply { mkdirs() }
        val wanted = File(directory,"票据.txt").apply { writeText("选中项") }
        val other = File(root,"omit.txt").apply { writeText("excluded") }
        val dest = File(root,"accepted").apply { mkdirs() }
        val receiver = Mobile.startNamed(File(root,"id").path,dest.path,"Target",53834) {
            events.offer(JSONObject(it))
        }
        try {
            val endpoint = "127.0.0.1:53834"
            val info = JSONObject(server.probe(endpoint,""))
            check(info.getString("alias")=="Target")
            val pin=info.getString("fingerprint")
            check(runCatching { server.probe(endpoint, "00".repeat(32)) }.isFailure)
            val result = java.util.concurrent.FutureTask {
                server.sendBatch("batch",endpoint,pin,org.json.JSONArray(listOf(directory.path,other.path)).toString())
            }
            thread { result.run() }
            val request=await("request","receive")
            val task=request.getString("Task")
            val files=request.getJSONArray("Files")
            check(files.length()==2)
            val id=(0 until files.length()).map { files.getJSONObject(it) }
                .single { it.getString("fileName")=="旅行/票据.txt" }.getString("id")
            val sink=object : mobile.Destination {
                override fun skip(name:String)=false
                override fun publish(name:String,path:String) {
                    check(name=="旅行/票据.txt")
                    File(path).copyTo(File(dest,name))
                }
            }
            val ids=org.json.JSONArray(listOf(id)).toString()
            check(!receiver.accept(task,"[]",root.path,sink))
            check(!receiver.accept("wrong",ids,root.path,sink))
            check(receiver.accept(task,ids,root.path,sink))
            check(!receiver.accept(task,ids,root.path,sink))
            result.get(10,TimeUnit.SECONDS)
            check(File(dest,"旅行/票据.txt").readText()==wanted.readText())
            check(!File(dest,other.name).exists())
            check(root.listFiles()!!.none { it.extension=="part" })
        } finally { receiver.close() }
    }

    @Test fun publicDownloadsConflictPolicy() {
        Assume.assumeTrue(android.os.Build.VERSION.SDK_INT>=29)
        val key=UUID.randomUUID().toString()
        val name="$key.txt"
        val src=File(root,"sample.txt").apply { writeText("first") }
        val resolver=context.contentResolver
        val collection=android.provider.MediaStore.Downloads.EXTERNAL_CONTENT_URI
        fun entries():Map<String,android.net.Uri> {
            val found=mutableMapOf<String,android.net.Uri>()
            resolver.query(collection,arrayOf("_id","_display_name"),
                "_display_name LIKE ?", arrayOf("$key%"),null)!!.use { c->
                while(c.moveToNext()) found[c.getString(1)]=android.content.ContentUris.withAppendedId(collection,c.getLong(0))
            }
            return found
        }
        fun read()=resolver.openInputStream(entries().getValue(name))!!.bufferedReader().use { it.readText() }
        try {
            val rename=Inbox(context,"",0)
            check(runCatching { rename.publish("../test",src.path) }.isFailure)
            rename.publish(name,src.path)
            check(Inbox(context,"",1).skip(name))
            src.writeText("second")
            Inbox(context,"",1).publish(name,src.path)
            check(read()=="first")
            rename.publish(name,src.path)
            check(entries().size==2 && read()=="first")
            Inbox(context,"",2).publish(name,src.path)
            check(entries().size==2 && read()=="second")
        } finally { entries().values.forEach { resolver.delete(it,null,null) } }
    }

    @Before fun start() {
        server = Mobile.start(root.path, inbox.path, 53831) { events.offer(JSONObject(it)) }
    }

    @After fun close() {
        if (::server.isInitialized) server.close()
        root.deleteRecursively()
    }

    private fun await(kind: String, direction: String = ""): JSONObject {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(12)
        while (true) {
            val e = events.poll(deadline - System.nanoTime(), TimeUnit.NANOSECONDS)
                ?: error("Missing $direction $kind")
            if (e.getString("Kind") == "error") error(e.toString())
            if (e.getString("Kind") == kind && e.getString("Direction") == direction) return e
        }
    }

    private fun request(name: String): String {
        val e = await("request", "receive")
        check(e.getString("Peer").endsWith(" @ 127.0.0.1"))
        check(e.getInt("Count") == 1 && e.getJSONArray("Files").getJSONObject(0).getString("fileName") == name)
        return e.getString("Task")
    }

    @Test fun windowsRoundTrip() {
        Assume.assumeTrue(InstrumentationRegistry.getArguments().getString("windows") == "yes")
        val src = File(root, "roundtrip.bin")
        src.outputStream().use { out ->
            val block = ByteArray(65536) { it.toByte() }
            repeat(16) { out.write(block) }
        }
        server.send("out", "127.0.0.1:53832", "", src.path)
        check(await("progress", "send").getLong("Bytes") > 0)
        await("completed", "send")
        check(server.reply(request(src.name), true))
        check(await("progress", "receive").getLong("Bytes") > 0)
        await("completed", "receive")
        val received = File(inbox, src.name)
        check(src.length() == received.length())
        fun hash(f: File) = MessageDigest.getInstance("SHA-256").digest(f.readBytes())
        check(hash(src).contentEquals(hash(received)))
    }

    @Test fun rejectAndCancel() {
        val src = File(root, "cancel.bin")
        src.outputStream().use { out ->
            val bytes = ByteArray(65536)
            repeat(128) { out.write(bytes) }
        }
        for (mode in listOf("reject", "receive", "send")) {
            var failure: Exception? = null
            val worker = thread {
                try { server.send(mode, "127.0.0.1:53831", "", src.path) }
                catch (e: Exception) { failure = e }
            }
            val id = request(src.name)
            check(!server.reply("stale", true))
            check(server.reply(id, mode != "reject"))
            if (mode != "reject") {
                await("progress", "receive")
                if (mode == "receive") server.cancelReceive(id) else server.cancelSend(mode)
            }
            worker.join(10000)
            check(!worker.isAlive && failure != null) { "Did not stop $mode" }
            if (mode == "reject") check(failure.toString().contains("403"))
            for (i in 1..100) {
                if (inbox.list()!!.isEmpty()) break
                Thread.sleep(20)
            }
            check(inbox.list()!!.isEmpty()) { "Leftovers after $mode" }
            events.clear()
        }
    }

    @Test fun multicastBetweenNodes() {
        val indices = multicastIndices()
        val other = Mobile.start(File(root,"peer").path, File(root,"other").path, 53833) {}
        val workers = listOf(server, other).map { node ->
            thread { runCatching { node.discover(indices) }.onFailure {
                events.offer(JSONObject().put("Kind","error").put("Name",it.message))
            } }
        }
        try {
            while (!await("device").getString("Peer").endsWith(":53833")) {
                // Ignore unrelated peers on the emulator network.
            }
        } finally {
            other.close()
            server.close()
            workers.forEach { it.join(3000) }
        }
    }
}
