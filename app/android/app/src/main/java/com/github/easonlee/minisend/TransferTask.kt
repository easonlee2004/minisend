package com.github.easonlee.minisend

internal data class Issue(val name:String, val state:String, val reason:String) {
    val label get() = when(state) {
        "unknown" -> "结果未知"
        "failed" -> "失败"
        "unsent" -> "未发送"
        "unavailable" -> "来源不可用"
        else -> "已跳过"
    }
}

internal data class Task(
    val id:String, val send:Boolean, val peer:String, val count:Int, val total:Long, val state:String,
    val bytes:Long=0, val file:String="", val ended:Boolean=false, val reason:String="",
    val saved:Int=0, val denied:Int=0, val issues:List<Issue> = emptyList(),
    val retryable:Boolean=false, val retry:Boolean=false, val granted:Boolean=false,
    val order:Long=0, val speed:Long=0, val left:Long=0, val updated:Long=0,
    val baseBytes:Long=0, val baseSaved:Int=0, val automatic:Boolean=false
) {
    val queued get()=order>0
    val progress get()=when {
        total>0 -> bytes.toDouble()/total
        count>0 -> saved.toDouble()/count
        else -> 0.0
    }.coerceIn(0.0,1.0).toFloat()
    val unknown get()=issues.any { it.state=="unknown" }
    val knownRetry get()=issues.any { it.state=="failed" || it.state=="unsent" }
    fun enqueue(sequence:Long)=copy(order=sequence,ended=false,retry=ended,
        state=if(ended)"等待重发" else "等待发送",retryable=false,reason="",file="",speed=0)
    fun begin()=copy(order=0,state="校验设备",baseBytes=bytes,baseSaved=saved,issues=emptyList())
    fun grant(n:Int,size:Long)=copy(count=if(granted)count else n,total=if(granted)total else size,
        denied=if(granted)denied else (count-n).coerceAtLeast(0),granted=true,state=if(send)"发送中" else "接收中")
    fun advance(unique:Long,success:Int,rate:Long,remaining:Long,now:Long)=copy(
        bytes=baseBytes+unique,saved=baseSaved+success,speed=rate,left=remaining,updated=now)
}

internal fun taskGroups(tasks:Collection<Task>)=listOf(
    "正在传输" to tasks.filter { !it.queued && (!it.ended || it.automatic) },
    "等待队列" to tasks.filter { it.queued }.sortedBy { it.order },
    "异常任务" to tasks.filter { it.ended && !it.automatic }
).filter { it.second.isNotEmpty() }

internal fun validLimit(value:String)=value.toIntOrNull()?.takeIf { it in 1..32 }
