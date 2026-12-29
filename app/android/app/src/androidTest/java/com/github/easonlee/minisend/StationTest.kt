package com.github.easonlee.minisend

import android.net.Uri
import android.os.SystemClock
import android.view.accessibility.AccessibilityNodeInfo
import androidx.test.core.app.ActivityScenario
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Test

class StationTest {
    private val instrumentation = InstrumentationRegistry.getInstrumentation()
    private val automation = instrumentation.uiAutomation

    private fun find(node: AccessibilityNodeInfo?, label: String): AccessibilityNodeInfo? {
        node ?: return null
        if (node.text?.toString() == label || node.contentDescription?.toString() == label) return node
        for (i in 0 until node.childCount) find(node.getChild(i), label)?.let { return it }
        return null
    }

    private fun awaitText(label: String): AccessibilityNodeInfo {
        val deadline = SystemClock.elapsedRealtime() + 5000
        while (SystemClock.elapsedRealtime() < deadline) {
            find(automation.rootInActiveWindow, label)?.let { return it }
            SystemClock.sleep(80)
        }
        error("Missing label $label")
    }

    private fun tap(label: String, action: Int = AccessibilityNodeInfo.ACTION_CLICK) {
        var node = awaitText(label)
        while (node.actionList.none { it.id == action }) node = checkNotNull(node.parent)
        check(node.performAction(action))
        instrumentation.waitForIdleSync()
    }

    @Test fun removeItemsFromBothViewsAndHome() {
        ActivityScenario.launch(MainActivity::class.java).use { scenario ->
            awaitText("查看清单 ›")
            val model = checkNotNull(TransferService.instance)
            val files = listOf("旅行/照片/a.txt", "旅行/b.txt", "旅行/c.txt", "d.txt").map {
                Source(Uri.EMPTY, it.substringAfterLast('/'), 10, it)
            }
            val oldGrid = model.grid
            scenario.onActivity {
                check(model.files.isEmpty())
                model.grid = false
                model.files.addAll(files)
            }
            try {
                awaitText("待发送 4 个文件 · 40 B")
                tap("查看清单 ›")
                tap("旅行")
                tap("照片")
                awaitText("待发送 4 个文件 · 40 B")
                tap("移除 a.txt")
                awaitText("旅行/")
                awaitText("待发送 3 个文件 · 30 B")
                scenario.onActivity { assertEquals(files.drop(1), model.files.toList()) }
                tap("网格")
                awaitText("列表")
                tap("返回")
                awaitText("全部文件")
                tap("移除 旅行")
                awaitText("待发送 1 个文件 · 10 B")
                scenario.onActivity { assertEquals(listOf(files.last()), model.files.toList()) }
                tap("完成")
                awaitText("查看清单 ›")
                tap("移除 d.txt")
                awaitText("添加文件开始发送")
                scenario.onActivity {
                    check(model.files.isEmpty() && !model.canSend && !model.checklist)
                    model.files.addAll(files)
                }
                tap("移除 旅行")
                awaitText("待发送 1 个文件 · 10 B")
                scenario.onActivity { check(!model.checklist) }
            } finally {
                scenario.onActivity {
                    model.files.removeAll(files.toSet())
                    model.checklist = false
                    model.checklistPath = ""
                    model.grid = oldGrid
                    model.prefs.edit().putBoolean("grid", oldGrid).apply()
                }
            }
        }
    }
}
