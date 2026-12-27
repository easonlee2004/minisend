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

    @Test fun selectionSurvivesBackAndManagementDoesNotChangeBatch() {
        ActivityScenario.launch(MainActivity::class.java).use { scenario ->
            awaitText("查看清单 ›")
            val model = checkNotNull(TransferService.instance)
            val files = listOf("a.txt", "b.txt").map { Source(Uri.EMPTY, it, 10, "旅行/$it") }
            scenario.onActivity {
                check(model.files.isEmpty())
                model.files.addAll(files)
                files.forEach { model.checked[it] = true }
            }
            fun back() {
                scenario.onActivity { it.onBackPressedDispatcher.onBackPressed() }
                instrumentation.waitForIdleSync()
            }
            try {
                tap("查看清单 ›")
                tap("旅行")
                tap("a.txt")
                tap("b.txt", AccessibilityNodeInfo.ACTION_LONG_CLICK)
                awaitText("移出清单")
                check(find(automation.rootInActiveWindow, "清空清单") == null)
                tap("移出清单")
                awaitText("移出所选的 1 项？")
                tap("返回")
                awaitText("移出清单")
                back()
                awaitText("返回")
                back()
                awaitText("已选 1/2")
                back()
                awaitText("查看清单 ›")
                awaitText("已选 1/2")
                scenario.onActivity {
                    assertEquals(files, model.files.toList())
                    assertEquals(setOf(files.last()), model.checked.keys.toSet())
                }
                tap("传输")
                tap("历史记录")
                back()
                awaitText("已选 1/2")
            } finally {
                scenario.onActivity {
                    model.files.removeAll(files.toSet())
                    files.forEach { model.checked.remove(it) }
                    model.checklist = false
                    model.historyTab = false
                }
            }
        }
    }
}
