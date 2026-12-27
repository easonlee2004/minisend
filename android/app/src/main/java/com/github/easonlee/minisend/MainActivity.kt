package com.github.easonlee.minisend

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts.*
import androidx.activity.viewModels
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import com.github.easonlee.minisend.ui.theme.MiniSendTheme

class MainActivity : ComponentActivity() {
    private val model by viewModels<TransferModel>()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent {
            MiniSendTheme {
                Scaffold { padding ->
                    Column(
                        Modifier.padding(padding).verticalScroll(rememberScrollState()).padding(20.dp),
                        verticalArrangement = Arrangement.spacedBy(12.dp)
                    ) {
                        Text("MiniSend · 联调", style = MaterialTheme.typography.headlineMedium)
                        val permission = rememberLauncherForActivityResult(RequestPermission()) {
                            if (it) model.start()
                        }
                        fun connect() {
                            if (Build.VERSION.SDK_INT >= 37 &&
                                checkSelfPermission(Manifest.permission.ACCESS_LOCAL_NETWORK) != PackageManager.PERMISSION_GRANTED
                            ) permission.launch(Manifest.permission.ACCESS_LOCAL_NETWORK)
                            else model.start()
                        }
                        LaunchedEffect(Unit) { connect() }
                        Text(model.status)
                        if (!model.ready) {
                            Button(onClick = { connect() }) { Text("允许局域网访问并启动") }
                        } else {
                            Panel(model)
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun Panel(m: TransferModel) {
    val picker = rememberLauncherForActivityResult(OpenDocument()) { uri -> uri?.let { m.select(it) } }
    Text("接收 · 应用私有目录 incoming", style = MaterialTheme.typography.titleMedium)
    Text(m.receiving)
    if (m.offer != null) {
        Row {
            Button(onClick = { m.reply(true) }) { Text("全部接收") }
            TextButton(onClick = { m.reply(false) }) { Text("拒绝") }
        }
    } else if (m.receiveId.isNotEmpty()) {
        OutlinedButton(onClick = m::cancelReceive) { Text("取消接收") }
    }
    HorizontalDivider()
    Text("发送", style = MaterialTheme.typography.titleMedium)
    Text(m.discovery)
    m.peers.forEach { (addr, peer) ->
        TextButton(onClick = { m.destination(addr, peer.second) }, enabled = !m.busy) {
            Text(peer.first + " · " + addr)
        }
    }
    OutlinedTextField(m.target, { m.destination(it, "") }, singleLine = true,
        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Ascii),
        label = { Text("IPv4 地址，默认端口 53317") }, enabled = !m.busy)
    OutlinedButton(onClick = { picker.launch(arrayOf("*/*")) }, enabled = !m.busy) {
        Text(m.fileName ?: "选择文件")
    }
    Text(m.sending)
    if (m.busy) {
        Button(onClick = m::cancelSend) { Text("取消发送") }
    } else {
        Button(onClick = m::send, enabled = m.fileName != null && m.target.isNotBlank()) {
            Text("确认发送")
        }
    }
}
