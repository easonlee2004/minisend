package com.github.easonlee.minisend

import android.Manifest
import android.app.NotificationManager
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.core.content.ContextCompat

class MainActivity : ComponentActivity() {
    private val permissions = registerForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) {
        if (allowed()) startNode()
    }
    private val shares = mutableStateListOf<Uri>()

    private fun allowed() = Build.VERSION.SDK_INT < 37 ||
        checkSelfPermission(Manifest.permission.ACCESS_LOCAL_NETWORK)==PackageManager.PERMISSION_GRANTED

    private fun startNode() {
        ContextCompat.startForegroundService(this, Intent(this,TransferService::class.java))
    }

    private fun request() {
        val needed=buildList {
            if (Build.VERSION.SDK_INT>=37) add(Manifest.permission.ACCESS_LOCAL_NETWORK)
            if (Build.VERSION.SDK_INT>=33) add(Manifest.permission.POST_NOTIFICATIONS)
            if (Build.VERSION.SDK_INT==28) add(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        }.filter { checkSelfPermission(it)!=PackageManager.PERMISSION_GRANTED }
        if (needed.isEmpty()) startNode() else permissions.launch(needed.toTypedArray())
    }

    @Suppress("DEPRECATION")
    private fun shared(intent: Intent) {
        val incoming=when(intent.action) {
            Intent.ACTION_SEND -> listOfNotNull(intent.getParcelableExtra<Uri>(Intent.EXTRA_STREAM))
            Intent.ACTION_SEND_MULTIPLE -> intent.getParcelableArrayListExtra<Uri>(Intent.EXTRA_STREAM).orEmpty()
            else -> return
        }
        shares.addAll(incoming.filter { it.scheme=="content" })
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        shared(intent)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (savedInstanceState==null) shared(intent)
        setContent {
            val model=TransferService.instance
            if (model==null) {
                MaterialTheme { Surface { Button(onClick=::request) { Text("允许局域网访问并启动 MiniSend") } } }
            } else {
                LaunchedEffect(model,shares.size) {
                    if (shares.isNotEmpty()) {
                        model.add(shares.toList())
                        shares.clear()
                        model.page=0
                    }
                }
                Station(model)
            }
        }
        if (savedInstanceState==null && !getPreferences(0).getBoolean("asked",false)) {
            getPreferences(0).edit().putBoolean("asked",true).apply()
            request()
        }
    }

    override fun onStart() {
        super.onStart()
        TransferService.visible=true
        if (allowed() && TransferService.instance==null) startNode()
        TransferService.instance?.let {
            it.notifications=getSystemService(NotificationManager::class.java).areNotificationsEnabled()
            it.service.notifyRequest()
        }
    }

    override fun onStop() {
        TransferService.visible=false
        TransferService.instance?.service?.notifyRequest()
        super.onStop()
    }
}
