package com.github.easonlee.minisend

import android.content.ContentResolver
import android.content.ContentUris
import android.content.ContentValues
import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.DocumentsContract as DC
import android.provider.DocumentsContract.Document as Doc
import android.provider.MediaStore
import android.provider.OpenableColumns
import androidx.annotation.RequiresApi
import mobile.Destination
import java.io.File
import java.util.UUID

internal const val DEFAULT_DIR = "Download/MiniSend"
internal val policies = listOf("自动重命名", "跳过", "覆盖")
internal data class Source(val uri: Uri, val name: String, val size: Long, val path: String = name)

private fun safe(part: String): String {
    require(part.isNotBlank() && part != "." && part != ".." &&
        part.none { it == '/' || it == '\\' || it == ':' || it.isISOControl() }) { "无效文件名" }
    return part
}

private fun ContentResolver.children(parent: Uri): List<Triple<Uri, String, String>> {
    val list = DC.buildChildDocumentsUriUsingTree(parent, DC.getDocumentId(parent))
    return checkNotNull(query(list, arrayOf(Doc.COLUMN_DOCUMENT_ID, Doc.COLUMN_DISPLAY_NAME,
        Doc.COLUMN_MIME_TYPE), null, null, null)).use { c ->
        buildList {
            while (c.moveToNext()) add(Triple(DC.buildDocumentUriUsingTree(parent, c.getString(0)),
                c.getString(1), c.getString(2)))
        }
    }
}

private fun treeRoot(uri: Uri) = DC.buildDocumentUriUsingTree(uri, DC.getTreeDocumentId(uri))

internal fun ContentResolver.scan(uri: Uri, tree: Boolean): List<Source> {
    require(uri.scheme == "content") { "仅支持系统授权的文件" }
    val result = mutableListOf<Source>()
    val visited = mutableSetOf<Uri>()
    fun walk(item: Uri, prefix: String, directory: Boolean) {
        check(visited.add(item) && prefix.length < 4096) { "目录循环或层级过深" }
        val (name, length) = checkNotNull(query(item, arrayOf(OpenableColumns.DISPLAY_NAME,
            OpenableColumns.SIZE), null, null, null)).use {
            check(it.moveToFirst()) { "文件不可用" }
            val display = it.getColumnIndex(OpenableColumns.DISPLAY_NAME)
            val size = it.getColumnIndex(OpenableColumns.SIZE)
            val name = if (display < 0) null else it.getString(display)
            safe(name ?: "file.bin") to if (size < 0 || it.isNull(size)) -1L else it.getLong(size)
        }
        val relative = prefix + name
        if (directory) {
            children(item).forEach { (child, _, type) -> walk(child, "$relative/", type == Doc.MIME_TYPE_DIR) }
        } else result.add(Source(item, name, length, relative))
    }
    walk(if (tree) treeRoot(uri) else uri, "", tree)
    require(result.isNotEmpty()) { "目录中没有文件" }
    return result
}

internal fun uniquePath(path: String, used: Set<String>): String {
    if (path !in used) return path
    val dot = path.lastIndexOf('.').takeIf { it > path.lastIndexOf('/') + 1 } ?: path.length
    var i = 1
    while (true) {
        val candidate = path.take(dot) + " (" + i++ + ")" + path.drop(dot)
        if (candidate !in used) return candidate
    }
}

// Publication is serialized for concurrent uploads to the same destination.
internal class Inbox(context: Context, private val tree: String, private val policy: Int) : Destination {
    private val resolver = context.contentResolver
    private fun parts(name: String) = name.split('/').map(::safe)

    @Synchronized override fun skip(name: String): Boolean {
        val p = parts(name)
        if (policy != 1) return false
        if (tree.isNotEmpty()) {
            val parent = parent(p, false) ?: return false
            return resolver.children(parent).any { it.second == p.last() }
        }
        return if (Build.VERSION.SDK_INT >= 29) existing(p) != null else legacy(p).exists()
    }

    @Synchronized override fun publish(name: String, path: String) {
        val p = parts(name)
        val src = File(path)
        if (tree.isNotEmpty()) publishTree(p, src)
        else if (Build.VERSION.SDK_INT >= 29) publishDownload(p, src)
        else {
            val file = legacy(p)
            val dir = checkNotNull(file.parentFile)
            check(dir.mkdirs() || dir.isDirectory)
            if (file.exists() && policy == 1) return
            val dest = if (policy == 0) File(dir, uniquePath(file.name, dir.list().orEmpty().toSet())) else file
            val temp = File.createTempFile("ms-", ".part", dir)
            try {
                src.copyTo(temp, overwrite = true)
                check(temp.renameTo(dest)) { "保存失败" }
            } finally { temp.delete() }
        }
    }

    @Suppress("DEPRECATION")
    private fun legacy(p: List<String>): File {
        val root = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "MiniSend")
        val dest = File(root, p.joinToString("/"))
        require(dest.canonicalPath.startsWith(root.canonicalPath + "/"))
        return dest
    }

    private fun parent(p: List<String>, create: Boolean): Uri? {
        var dir = treeRoot(Uri.parse(tree))
        for (name in p.dropLast(1)) {
            val found = resolver.children(dir).firstOrNull { it.second == name }
            dir = when {
                found != null -> { check(found.third == Doc.MIME_TYPE_DIR); found.first }
                create -> checkNotNull(DC.createDocument(resolver, dir, Doc.MIME_TYPE_DIR, name))
                else -> return null
            }
        }
        return dir
    }

    private fun write(uri: Uri, file: File) {
        checkNotNull(resolver.openOutputStream(uri, "w")).use { out ->
            file.inputStream().use { check(it.copyTo(out, 65536) == file.length()) }
        }
    }

    private fun publishTree(p: List<String>, src: File) {
        val dir = checkNotNull(parent(p, true))
        val entries = resolver.children(dir)
        val old = entries.firstOrNull { it.second == p.last() }
        check(old?.third != Doc.MIME_TYPE_DIR) { "已存在同名文件夹" }
        if (old != null && policy == 1) return
        val target = if (policy == 0) uniquePath(p.last(), entries.map { it.second }.toSet()) else p.last()
        val token = UUID.randomUUID().toString()
        val tmp = checkNotNull(DC.createDocument(resolver, dir, "application/octet-stream", "$token.part"))
        var backup: Uri? = null
        try {
            write(tmp, src)
            if (old != null && policy == 2) backup = checkNotNull(DC.renameDocument(resolver, old.first, "$token.bak"))
            checkNotNull(DC.renameDocument(resolver, tmp, target)) { "此目录不支持安全重命名" }
        } catch (e: Exception) {
            backup?.let { runCatching { DC.renameDocument(resolver, it, target) } }
            runCatching { DC.deleteDocument(resolver, tmp) }
            throw e
        }
        backup?.let { runCatching { DC.deleteDocument(resolver, it) } }
    }

    private fun relative(p: List<String>) = DEFAULT_DIR + "/" + p.dropLast(1).joinToString("/").let {
        if (it.isEmpty()) "" else "$it/"
    }

    @RequiresApi(29)
    private fun existing(p: List<String>): Uri? {
        val collection = MediaStore.Downloads.EXTERNAL_CONTENT_URI
        return resolver.query(collection, arrayOf("_id"), "relative_path=? AND _display_name=?",
            arrayOf(relative(p), p.last()), null)?.use {
            if (it.moveToFirst()) ContentUris.withAppendedId(collection, it.getLong(0)) else null
        }
    }

    @RequiresApi(29)
    private fun publishDownload(p: List<String>, src: File) {
        val old = existing(p)
        if (old != null && policy == 1) return
        val overwrite = old != null && policy == 2
        val values = ContentValues().apply {
            put("_display_name", p.last())
            put("relative_path", relative(p))
            put("is_pending", 1)
        }
        val uri = checkNotNull(resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values))
        var backup = false
        try {
            write(uri, src)
            if (overwrite) {
                val temp = ContentValues().apply { put("_display_name", UUID.randomUUID().toString()+".bak") }
                check(resolver.update(old!!, temp, null, null) == 1)
                backup = true
            }
            values.clear()
            if (overwrite) values.put("_display_name", p.last())
            values.put("is_pending", 0)
            check(resolver.update(uri, values, null, null) == 1) { "保存失败" }
        } catch (e: Exception) {
            runCatching { resolver.delete(uri, null, null) }
            if (backup) runCatching { resolver.update(old!!, ContentValues().apply {
                put("_display_name", p.last()) }, null, null) }
            throw e
        }
        if (backup) runCatching { resolver.delete(old!!, null, null) }
    }
}

// Reopen the original URI on each attempt. Compare the staged content even
// when a provider reports no size or a replacement has the same length.
internal fun ContentResolver.stage(source:Source,dir:File,checkActive:()->Unit):String {
    val tmp=File(dir,source.path)
    check(tmp.canonicalPath.startsWith(dir.canonicalPath+"/"))
    tmp.parentFile?.mkdirs()
    check(tmp.createNewFile())
    val digest=java.security.MessageDigest.getInstance("SHA-256")
    checkNotNull(openInputStream(source.uri)) { "文件不可用" }.use { input ->
        tmp.outputStream().use { out ->
            val buf=ByteArray(65536)
            while(true) {
                checkActive()
                val n=input.read(buf)
                if(n<0)break
                digest.update(buf,0,n)
                out.write(buf,0,n)
            }
        }
    }
    return org.json.JSONObject().put("Path",tmp.path)
        .put("Stamp",android.util.Base64.encodeToString(digest.digest(),android.util.Base64.NO_WRAP)).toString()
}
