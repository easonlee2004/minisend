package com.github.easonlee.minisend

import org.junit.Assert.*
import org.junit.Test

class TransferTaskTest {
    private val first=Task("a",true,"PC",100,1000,"等待")
    @Test fun grantsAndRetry() {
        val approved=first.grant(80,800)
        val done=approved.advance(800,80,0,0,100)
        assertEquals(20,done.denied)
        assertEquals(1f,done.progress)
        val partial=approved.advance(500,50,100,300,123).copy(ended=true,retryable=true)
        val retry=partial.enqueue(1)
        assertTrue(retry.queued && retry.retry && !retry.retryable)
        val next=retry.begin().grant(30,300).advance(80,8,20,220,300)
        assertEquals(580L,next.bytes)
        assertEquals(58,next.saved)
        assertEquals(80,next.count)
        assertEquals(20,next.denied)
        assertEquals(800L,next.total)
    }

    @Test fun queueAndGroups() {
        val error=first.copy(ended=true,issues=listOf(Issue("x","unknown","lost")))
        val list=listOf(first.copy(id="b").enqueue(2),error,first.copy(id="c").enqueue(1))
        assertTrue(error.unknown && !error.knownRetry)
        val groups=taskGroups(list)
        assertEquals(listOf("等待队列","异常任务"),groups.map { it.first })
        assertEquals(listOf("c","b"),groups.first().second.map { it.id })
        assertEquals(groups,taskGroups(list.reversed()))
        assertTrue(taskGroups(emptyList()).isEmpty())
    }

    @Test fun sharedProgress() {
        java.io.File("../../../packages/transfer/testdata/progress.csv").readLines().drop(1).forEach { row ->
            val x=row.split(",").map { it.toInt() }
            val t=first.copy(count=x[0]).grant(x[1],x[2].toLong())
                .copy(bytes=x[3].toLong(),saved=x[4],ended=true)
                .enqueue(1).begin().grant(x[5],x[6].toLong()).advance(x[7].toLong(),x[8],0,0,0)
            assertEquals(row,x[9].toLong(),t.bytes)
            assertEquals(row,x[10],t.saved)
            assertEquals(row,x[11],t.denied)
            assertEquals(row,x[1],t.count)
            assertEquals(row,x[2].toLong(),t.total)
        }
    }

    @Test fun concurrency() {
        assertEquals(32,validLimit("32"))
        assertEquals(1,validLimit("1"))
        listOf("","33","2.3","0","-1").forEach { assertNull(validLimit(it)) }
    }
}
