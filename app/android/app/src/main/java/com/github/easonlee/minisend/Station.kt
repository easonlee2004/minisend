package com.github.easonlee.minisend

import android.content.*
import android.net.Uri
import android.provider.Settings
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts.*
import androidx.compose.foundation.*
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.*
import androidx.compose.foundation.lazy.grid.*
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.*
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.scale
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.state.ToggleableState
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.*
import androidx.compose.ui.window.DialogProperties
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.net.NetworkInterface

private val blue=Color(0xff0966ba)
private val rounded=RoundedCornerShape(16.dp)
private val gap=Arrangement.spacedBy(10.dp)
private val colors @Composable get()=MaterialTheme.colorScheme

@Composable
internal fun Station(m: TransferModel) {
    val dark=m.theme==2 || m.theme==0 && isSystemInDarkTheme()
    val view=LocalView.current
    SideEffect {
        val window=(view.context as? android.app.Activity)?.window
        if(window!=null) androidx.core.view.WindowCompat.getInsetsController(window,view).apply {
            isAppearanceLightStatusBars=!dark
            isAppearanceLightNavigationBars=!dark
        }
    }
    val palette=if (dark) darkColorScheme(primary=Color(0xff93cbff),surface=Color(0xff202c37),
        background=Color(0xff18212d),primaryContainer=Color(0xff173b61),onSurface=Color(0xffeff6fe),
        onBackground=Color(0xffeff6fe),onSurfaceVariant=Color(0xffb1c2d0))
    else lightColorScheme(primary=Color(0xff075797),surface=Color.White,background=Color(0xfff1f5fa),
        primaryContainer=Color(0xffe3effb),onSurface=Color(0xff182b3c),onBackground=Color(0xff182b3c),
        onSurfaceVariant=Color(0xff576b7b))
    MaterialTheme(colorScheme=palette) {
        val snack=remember { SnackbarHostState() }
        LaunchedEffect(m.message) {
            if (m.message.isNotEmpty()) {
                snack.showSnackbar(m.message)
                m.message=""
            }
        }
        val state=androidx.compose.runtime.saveable.rememberSaveableStateHolder()
        Scaffold(snackbarHost={ SnackbarHost(snack) },bottomBar={
            if (!m.checklist) NavigationBar(containerColor=colors.surface) {
                listOf("设备","传输","设置").forEachIndexed { i,label ->
                    NavigationBarItem(selected=m.page==i,onClick={ m.page=i },
                        colors=NavigationBarItemDefaults.colors(indicatorColor=colors.primaryContainer,
                            selectedIconColor=colors.primary,selectedTextColor=colors.primary),icon={
                        BadgedBox(badge={ if(i==1 && m.active.isNotEmpty()) Badge { Text(m.active.size.toString()) } }) {
                            Glyph(listOf("desktop","transfer","settings")[i],LocalContentColor.current)
                        }
                    },label={ Text(label) })
                }
            }
        }) { padding ->
            Column(Modifier.fillMaxSize().padding(padding).padding(horizontal=16.dp)) {
                BackHandler(!m.checklist && m.page!=0) { m.page=0 }
                if(m.checklist) Checklist(m)
                else state.SaveableStateProvider(m.page) {
                    when(m.page) {
                        0 -> Home(m)
                        1 -> Transfers(m)
                        else -> Preferences(m)
                    }
                }
            }
        }
        m.offer?.let { request -> key(request.id) { Receive(m,request) } }
    }
}

@Composable private fun Heading(label:String, action:@Composable RowScope.()->Unit={}) {
    Row(Modifier.fillMaxWidth().heightIn(min=52.dp),verticalAlignment=Alignment.CenterVertically) {
        Text(label,Modifier.weight(1f),fontWeight=FontWeight.SemiBold,fontSize=18.sp)
        action()
    }
}

@Composable private fun Sub(text:String) {
    Text(text,fontSize=12.sp,color=colors.onSurfaceVariant,maxLines=2,overflow=TextOverflow.Ellipsis)
}

@Composable private fun Info(name:String,detail:String,modifier:Modifier=Modifier) {
    Column(modifier) {
        Text(name,maxLines=1,overflow=TextOverflow.Ellipsis,fontWeight=FontWeight.Medium)
        Sub(detail)
    }
}

@Composable private fun Primary(text:String,enabled:Boolean=true,modifier:Modifier=Modifier,click:()->Unit) {
    Button(onClick=click,enabled=enabled,modifier=modifier.heightIn(min=48.dp),shape=RoundedCornerShape(12.dp),
        colors=ButtonDefaults.buttonColors(containerColor=blue,contentColor=Color.White)) { Text(text) }
}

@Composable private fun Confirm(title:String,body:String,action:String,close:()->Unit,ok:()->Unit) {
    AlertDialog(onDismissRequest=close,title={ Text(title) },text={ Text(body) },
        dismissButton={ TextButton(onClick=close){Text("返回")} },
        confirmButton={ TextButton(onClick={ close();ok() }) { Text(action,color=colors.error) } })
}

@Composable private fun Edit(title:String,initial:String,close:()->Unit,apply:(String)->Boolean) {
    var input by remember { mutableStateOf(initial) }
    var bad by remember { mutableStateOf(false) }
    AlertDialog(onDismissRequest=close,title={ Text(title) },text={
        OutlinedTextField(input,{ input=it;bad=false },singleLine=true,isError=bad,
            keyboardOptions=KeyboardOptions(keyboardType=if(title=="设备名称") KeyboardType.Text else KeyboardType.Ascii),
            supportingText={ if(bad) Text("请检查输入内容") })
    },dismissButton={ TextButton(onClick=close){Text("取消")} },
        confirmButton={ TextButton(onClick={ if(input.isNotBlank() && apply(input.trim()))close() else bad=true }){Text("应用")} })
}

private fun sizeOf(items:List<Source>) = if(items.any { it.size<0 }) "大小待定" else formatSize(items.sumOf { it.size })
private fun groups(m:TransferModel,path:String="") = m.files.filter { it.path.startsWith(path) }
    .groupBy { it.path.removePrefix(path).substringBefore('/') }

private val glyphs=mapOf(
    "desktop" to "M3 4H21V17H3ZM12 17V21M8 21H16",
    "mobile" to "M6 2H18V22H6ZM11 19H13",
    "transfer" to "M3 7H21L16 2M21 17H3L8 22",
    "settings" to "M3 6H12M16 6H21M3 12H7M11 12H21M3 18H14M18 18H21M13 4V8M9 10V14M16 16V20",
    "相册" to "M3 4H21V20H3ZM3 16L9 10L14 15L17 12L21 16M16 8H17",
    "文件" to "M5 2H14L19 7V22H5ZM14 2V7H19M9 12H15M9 16H14",
    "文件夹" to "M2 5H10L13 8H22V20H2ZM2 10H22",
    "剪贴板" to "M8 5H5V21H19V5H16M8 3H16V7H8ZM9 12H15M9 16H14"
)

@Composable private fun Glyph(key:String,tint:Color=colors.primary) {
    val path=remember(key){PathParser().parsePathString(glyphs[key]?:glyphs.getValue("desktop")).toPath()}
    Canvas(Modifier.size(24.dp)) {
        scale(size.width/24f,pivot=Offset.Zero) { drawPath(path,tint,style=Stroke(1.8f)) }
    }
}

@Composable private fun Mark(name:String,folder:Boolean=false,uri:Uri?=null) {
    val resolver=LocalContext.current.contentResolver
    val image by produceState<android.graphics.Bitmap?>(null,uri) {
        value=null
        if(uri!=null && !folder && android.os.Build.VERSION.SDK_INT>=29) {
            value=withContext(Dispatchers.IO) {
                runCatching {
                    if(resolver.getType(uri)?.startsWith("image/")==true)
                        resolver.loadThumbnail(uri,android.util.Size(180,180),null) else null
                }.getOrNull()
            }
        }
    }
    image?.let {
        Image(it.asImageBitmap(),null,Modifier.size(44.dp).clip(RoundedCornerShape(10.dp)),contentScale=ContentScale.Crop)
        return
    }
    val label=if(folder)"目录" else name.substringAfterLast('.', "文件").uppercase().take(4)
    Surface(shape=RoundedCornerShape(10.dp),color=if(folder)Color(0xffffe6b6) else colors.primaryContainer) {
        Box(Modifier.size(44.dp),contentAlignment=Alignment.Center) {
            if(folder)Glyph("文件夹",Color(0xff885208))
            else Text(label,color=colors.primary,fontSize=12.sp,fontWeight=FontWeight.Bold)
        }
    }
}

@Composable private fun Summary(m:TransferModel,done:(()->Unit)?=null) {
    val selected=m.checked.keys.toList()
    Surface(shape=rounded,modifier=Modifier.padding(vertical=8.dp)) {
        Column(Modifier.fillMaxWidth().padding(12.dp),verticalArrangement=gap) {
            Info("整批已选 "+selected.size+" 个文件 · "+sizeOf(selected),m.selected?.let { "发送到 "+it.name+" · "+it.address } ?: "请选择在线设备")
            Row(Modifier.fillMaxWidth(),horizontalArrangement=gap) {
                if(done!=null) OutlinedButton(onClick=done,modifier=Modifier.weight(1f).heightIn(min=48.dp)) { Text("完成") }
                Primary("确认发送",m.canSend && m.loading==0,Modifier.weight(1.6f),m::send)
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable private fun ColumnScope.Home(m:TransferModel) {
    var adding by remember { mutableStateOf(false) }
    var manual by remember { mutableStateOf(false) }
    val resolver=m.service.contentResolver
    fun keep(uri:Uri){
        runCatching { resolver.takePersistableUriPermission(uri,Intent.FLAG_GRANT_READ_URI_PERMISSION) }
    }
    val picker=rememberLauncherForActivityResult(OpenMultipleDocuments()){ uris->
        if(uris.isNotEmpty()){uris.forEach(::keep);m.add(uris)}
    }
    val photos=rememberLauncherForActivityResult(PickMultipleVisualMedia()){ uris->
        if(uris.isNotEmpty()){uris.forEach(::keep);m.add(uris)}
    }
    val directory=rememberLauncherForActivityResult(OpenDocumentTree()){ uri->
        if(uri!=null){keep(uri);m.add(listOf(uri),true)}
    }
    val context=LocalContext.current
    Row(Modifier.fillMaxWidth().heightIn(min=62.dp),horizontalArrangement=gap,verticalAlignment=Alignment.CenterVertically) {
        Box(
            Modifier.size(36.dp).background(blue,RoundedCornerShape(11.dp)),
            contentAlignment=Alignment.Center
        ) {
            Image(painterResource(R.drawable.logo_mark), null, Modifier.size(24.dp))
        }
        Text("MiniSend",Modifier.weight(1f),fontSize=21.sp,fontWeight=FontWeight.Bold)
        Info(m.alias,m.status,Modifier.widthIn(max=144.dp))
    }
    if(!m.notifications) TextButton(onClick={
        context.startActivity(Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS)
            .putExtra(Settings.EXTRA_APP_PACKAGE,context.packageName))
    }){ Text("通知未开启，后台请求可能错过 ›") }
    Heading(if(m.loading>0)"正在读取文件…" else "待发送文件") {
        TextButton(onClick={m.checklist=true}){Text("查看清单 ›")}
    }
    Row(Modifier.fillMaxWidth().height(112.dp),horizontalArrangement=gap) {
        Surface(onClick={adding=true},shape=rounded,color=colors.primaryContainer,modifier=Modifier.fillMaxHeight().width(68.dp)) {
            Column(verticalArrangement=Arrangement.Center,horizontalAlignment=Alignment.CenterHorizontally) {
                Text("＋",fontSize=24.sp,color=colors.primary)
                Text("添加",color=colors.primary)
            }
        }
        if(m.checked.isEmpty()) Box(Modifier.fillMaxSize(),contentAlignment=Alignment.Center){Sub("添加或勾选文件开始发送")}
        else LazyRow(horizontalArrangement=gap) {
            items(groups(m).entries.filter { it.value.any(m.checked::containsKey) }) { (name,files)->
                val selected=files.filter { it in m.checked }
                val folder=files.first().path!=name
                Surface(shape=rounded,modifier=Modifier.width(114.dp).fillMaxHeight(),onClick={m.checklist=true}) {
                    Column(Modifier.padding(10.dp),verticalArrangement=Arrangement.SpaceEvenly) {
                        Mark(name,folder,files.first().uri)
                        Info(name,if(folder)"已选 "+selected.size+"/"+files.size else sizeOf(files))
                    }
                }
            }
        }
    }
    Heading("附近设备 · "+m.peers.size) {
        TextButton(onClick={manual=true}){Text("手动连接 ›")}
    }
    LazyColumn(Modifier.weight(1f),verticalArrangement=gap) {
        if(m.peers.isEmpty()) item { Sub("暂未发现设备，请检查局域网或手动连接。") }
        items(m.peers.values.sortedBy { it.name },key={it.address}) { device ->
            val selected=m.selected==device
            Surface(onClick={m.selected=if(selected)null else device},shape=rounded,
                color=if(selected)colors.primaryContainer else colors.surface,
                border=if(selected) BorderStroke(1.dp,blue) else null) {
                Row(Modifier.fillMaxWidth().padding(14.dp),verticalAlignment=Alignment.CenterVertically,horizontalArrangement=gap) {
                    Glyph(device.type)
                    Info(device.name,device.address,Modifier.weight(1f))
                    if(selected) Text("✓",color=colors.primary,fontWeight=FontWeight.Bold)
                }
            }
        }
    }
    Summary(m)
    if(manual) Edit("手动连接","",{manual=false}){ m.probe(it);true }
    if(adding) ModalBottomSheet(onDismissRequest={adding=false}) {
        Column(Modifier.padding(horizontal=18.dp).padding(bottom=26.dp),verticalArrangement=gap) {
            Heading("添加到清单")
            listOf(listOf("相册","文件"),listOf("文件夹","剪贴板")).forEach { pair ->
                Row(horizontalArrangement=gap) {
                    pair.forEach { title ->
                        Surface(Modifier.weight(1f).height(94.dp).clickable {
                            adding=false
                            when(title){
                                "相册" -> photos.launch(androidx.activity.result.PickVisualMediaRequest(PickVisualMedia.ImageAndVideo))
                                "文件" -> picker.launch(arrayOf("*/*"))
                                "文件夹" -> directory.launch(null)
                                else -> {
                                    val clip=context.getSystemService(ClipboardManager::class.java).primaryClip
                                    val uris=List(clip?.itemCount?:0){ clip!!.getItemAt(it).uri }.filterNotNull()
                                    m.add(uris)
                                }
                            }
                        },shape=rounded,color=colors.primaryContainer) {
                            Column(horizontalAlignment=Alignment.CenterHorizontally,verticalArrangement=Arrangement.Center){
                                Glyph(title)
                                Spacer(Modifier.height(6.dp))
                                Text(title,fontWeight=FontWeight.Medium)
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable private fun ColumnScope.Checklist(m:TransferModel) {
    var path by rememberSaveable { mutableStateOf("") }
    var managing by remember { mutableStateOf(false) }
    val marked=remember { mutableStateMapOf<String,Boolean>() }
    var confirm by remember { mutableStateOf("") }
    val grouped=groups(m,path)
    fun leave(){ managing=false;marked.clear() }
    fun back(){
        when {
            managing -> leave()
            path.isEmpty() -> m.checklist=false
            else -> path=path.dropLast(1).substringBeforeLast('/',"").let { if(it.isBlank()) "" else "$it/" }
        }
    }
    fun toggle(items:List<Source>){
        val off=items.all { it in m.checked }
        items.forEach { if(off)m.checked.remove(it) else m.checked[it]=true }
    }
    fun mark(name:String){ if(marked.remove(name)==null)marked[name]=true }
    BackHandler { back() }
    Heading(if(managing)"管理 · "+marked.size else "待发送文件") {
        TextButton(onClick={back()}){Text(if(managing)"取消" else "返回")}
        if(!managing) TextButton(onClick={
            m.grid=!m.grid;m.prefs.edit().putBoolean("grid",m.grid).apply()
        }) { Text(if(m.grid)"列表" else "网格") }
    }
    val all=grouped.values.flatten()
    val full=if(managing)grouped.keys.all { it in marked } else all.all { it in m.checked }
    Row(verticalAlignment=Alignment.CenterVertically) {
        Text(path.ifBlank { "全部文件" },Modifier.weight(1f),maxLines=1,overflow=TextOverflow.Ellipsis)
        TextButton(enabled=all.isNotEmpty(),onClick={
            if(managing){
                marked.clear()
                if(!full)grouped.keys.forEach { marked[it]=true }
            } else toggle(all)
        }){Text(if(full)"取消本层全选" else "本层全选")}
    }
    if(grouped.isEmpty()) Sub("清单为空，请返回添加文件")
    key(path) {
        LazyVerticalGrid(if(m.grid)GridCells.Fixed(2) else GridCells.Fixed(1),
            Modifier.weight(1f),horizontalArrangement=gap,verticalArrangement=gap) {
            items(grouped.entries.toList(),key={it.key}) { (name,files) ->
                val dir=files.first().path!=path+name
                val count=files.count { it in m.checked }
                val check=when{
                    managing -> ToggleableState(name in marked)
                    count==0 -> ToggleableState.Off
                    count==files.size -> ToggleableState.On
                    else -> ToggleableState.Indeterminate
                }
                fun select(){ if(managing)mark(name) else toggle(files) }
                val detail=if(dir)"已选 $count/"+files.size else sizeOf(files)
                Surface(Modifier.fillMaxWidth().combinedClickable(onClick={
                    if(dir && !managing)path+=name+"/" else select()
                },onLongClick={managing=true;mark(name)}),shape=rounded) {
                    if(m.grid) Column(Modifier.padding(12.dp),verticalArrangement=gap) {
                        Row(Modifier.fillMaxWidth(),horizontalArrangement=Arrangement.SpaceBetween) {
                            Mark(name,dir,files.first().uri)
                            TriStateCheckbox(check,onClick={select()})
                        }
                        Info(name,detail)
                    } else Row(Modifier.padding(8.dp),verticalAlignment=Alignment.CenterVertically,horizontalArrangement=gap) {
                        TriStateCheckbox(check,onClick={select()})
                        Mark(name,dir,files.first().uri)
                        Info(name,detail,Modifier.weight(1f))
                        if(dir&&!managing) Text("›",fontSize=24.sp)
                    }
                }
            }
        }
    }
    if(!managing) Summary(m){m.checklist=false}
    else Row(Modifier.fillMaxWidth().padding(vertical=12.dp),horizontalArrangement=Arrangement.SpaceBetween) {
        if(path.isEmpty()) TextButton(onClick={confirm="清空"}){Text("清空清单",color=colors.error)}
        Primary("移出清单",marked.isNotEmpty()){confirm="移出"}
    }
    if(confirm.isNotEmpty()){
        val action=confirm
        val remove=if(action=="清空")m.files.toList() else grouped.filterKeys { it in marked }.values.flatten()
        Confirm(if(action=="清空")"清空整份清单？" else "移出所选的 "+marked.size+" 项？",
            "涉及 "+remove.size+" 个文件，不会删除手机中的原文件。",action,{confirm=""}){
            m.files.removeAll(remove.toSet())
            remove.forEach { m.checked.remove(it) }
            leave()
        }
    }
}

@Composable
private fun TreeButton(path:String,change:(String)->Unit) {
    val context=LocalContext.current
    val picker=rememberLauncherForActivityResult(OpenDocumentTree()){ uri ->
        if(uri!=null) runCatching {
            context.contentResolver.takePersistableUriPermission(uri,Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION)
            change(uri.toString())
        }.onFailure { android.widget.Toast.makeText(context,"无法取得目录授权",android.widget.Toast.LENGTH_SHORT).show() }
    }
    Row(verticalAlignment=Alignment.CenterVertically) {
        Info("保存目录",if(path.isBlank())DEFAULT_DIR else Uri.parse(path).lastPathSegment.orEmpty(),Modifier.weight(1f))
        if(path.isNotEmpty())TextButton(onClick={change("")}) { Text("默认") }
        TextButton(onClick={picker.launch(null)}) { Text("更改") }
    }
}

@Composable
private fun Options(label:String,choices:List<String>,current:Int,select:(Int)->Unit) {
    var expanded by remember { mutableStateOf(false) }
    Box {
        Row(Modifier.fillMaxWidth().clickable { expanded=true }.heightIn(min=52.dp),
            verticalAlignment=Alignment.CenterVertically) {
            Text(label,Modifier.weight(1f))
            Text(choices[current]+"  ›",color=colors.primary)
        }
        DropdownMenu(expanded,onDismissRequest={expanded=false}) {
            choices.forEachIndexed { i,value ->
                DropdownMenuItem(text={Text(value)},onClick={expanded=false;select(i)})
            }
        }
    }
}

@Composable private fun Receive(m:TransferModel,request:Offer) {
    val chosen=remember(request.id) { mutableStateMapOf<String,Boolean>().apply {
        request.files.forEach { put(it.first,true) }
    } }
    var dir by rememberSaveable(request.id) { mutableStateOf(m.tree) }
    var policy by rememberSaveable(request.id) { mutableIntStateOf(m.policy) }
    val list=request.files.filter { it.first in chosen }
    androidx.compose.ui.window.Dialog(onDismissRequest={},
        properties=DialogProperties(dismissOnBackPress=false,dismissOnClickOutside=false,usePlatformDefaultWidth=false)) {
        Box(Modifier.fillMaxSize(),contentAlignment=Alignment.BottomCenter) {
            Surface(shape=RoundedCornerShape(topStart=22.dp,topEnd=22.dp)) {
                Column(Modifier.fillMaxWidth().navigationBarsPadding().padding(18.dp)) {
                    Heading("收到文件请求")
                    Info(request.peer,"已选 "+list.size+" / "+request.files.size+" · "+sizeOf(list.map { it.second }))
                    TextButton(onClick={
                        if(chosen.size==request.files.size)chosen.clear()
                        else request.files.forEach {chosen[it.first]=true}
                    }){Text(if(chosen.size==request.files.size)"取消全选" else "全选")}
                    LazyColumn(Modifier.weight(1f,fill=false).heightIn(max=330.dp)) {
                        items(request.files,key={it.first}) { (id,file) ->
                            Row(Modifier.fillMaxWidth().clickable {
                                if(chosen.remove(id)==null)chosen[id]=true
                            }.padding(vertical=8.dp),verticalAlignment=Alignment.CenterVertically,horizontalArrangement=gap) {
                                Checkbox(id in chosen,null)
                                Mark(file.name)
                                Info(file.name,formatSize(file.size),Modifier.weight(1f))
                            }
                        }
                    }
                    HorizontalDivider()
                    TreeButton(dir){dir=it}
                    Options("重名处理 · 仅本次",policies,policy){policy=it}
                    Row(horizontalArrangement=gap) {
                        OutlinedButton(onClick={if(m.offer?.id==request.id)m.answer(false)},modifier=Modifier.weight(1f)) {
                            Text("拒绝",color=colors.error)
                        }
                        Primary("接收 "+chosen.size+" 个文件",chosen.isNotEmpty(),Modifier.weight(1.6f)) {
                            if(m.offer?.id==request.id)m.answer(true,chosen.keys.toSet(),dir,policy)
                        }
                    }
                }
            }
        }
    }
}

@Composable private fun ColumnScope.Transfers(m:TransferModel) {
    var clear by remember {mutableStateOf(false)}
    var cancel by remember {mutableStateOf<Task?>(null)}
    Heading("传输") {
        if(m.historyTab && m.history.isNotEmpty()) TextButton(onClick={clear=true}){Text("清空全部",color=colors.error)}
    }
    TabRow(selectedTabIndex=if(m.historyTab)1 else 0,containerColor=colors.background) {
        Tab(!m.historyTab,onClick={m.historyTab=false},text={Text("当前任务 · "+m.active.size)})
        Tab(m.historyTab,onClick={m.historyTab=true},text={Text("历史记录")})
    }
    if(m.historyTab) LazyColumn(Modifier.weight(1f),contentPadding=PaddingValues(vertical=12.dp),verticalArrangement=gap){
        if(m.history.isEmpty())item {Sub("暂无传输记录")}
        items(m.history) { record ->
            Surface(shape=rounded) { Text(record,Modifier.fillMaxWidth().padding(14.dp),fontSize=14.sp) }
        }
    } else LazyColumn(Modifier.weight(1f),contentPadding=PaddingValues(vertical=12.dp),verticalArrangement=gap) {
        if(m.tasks.isEmpty())item {Sub("暂无进行中的传输")}
        items(m.tasks.values.sortedBy { it.ended },key={it.id}){ t->
            Surface(shape=rounded) {
                Column(Modifier.fillMaxWidth().padding(15.dp),verticalArrangement=gap) {
                    Info((if(t.send)"↑ 发送到 " else "↓ 接收自 ")+t.peer,t.count.toString()+" 个文件 · "+formatSize(t.total))
                    Text(t.state,color=colors.primary,fontWeight=FontWeight.Medium)
                    if(!t.ended && t.total>0 && t.bytes>0){
                        val progress=(t.bytes.toFloat()/t.total).coerceIn(0f,1f)
                        LinearProgressIndicator(progress={progress},modifier=Modifier.fillMaxWidth(),
                            color=if(t.send)blue else Color(0xff208669))
                        val rate=t.bytes*1000/t.ms.coerceAtLeast(1)
                        Sub((progress*100).toInt().toString()+"% · "+formatSize(t.bytes)+" · "+formatSize(rate)+
                            "/s · 剩余 "+(t.total-t.bytes).coerceAtLeast(0)/rate.coerceAtLeast(1)+" 秒")
                    }
                    Row(verticalAlignment=Alignment.CenterVertically) {
                        Text(t.file,Modifier.weight(1f),maxLines=1,overflow=TextOverflow.Ellipsis,fontSize=13.sp)
                        TextButton(onClick={if(t.ended)m.tasks.remove(t.id) else cancel=t}) {
                            Text(if(t.ended)"关闭" else if(t.send)"取消发送" else "取消接收",color=colors.error)
                        }
                    }
                }
            }
        }
    }
    if(clear) Confirm("清空全部历史？","仅删除传输摘要，已保存的文件不受影响。","清空",{clear=false}){
        m.history.clear();m.saveHistory()
    }
    cancel?.let { t ->
        Confirm("取消传输？","保留已经完成的文件。","确认取消",{cancel=null}){
            m.tasks[t.id]?.takeUnless { it.ended }?.let(m::cancel)
        }
    }
}

@Composable private fun Section(title:String,content:@Composable ColumnScope.()->Unit) {
    Text(title,Modifier.padding(top=14.dp,bottom=6.dp),color=colors.primary,fontWeight=FontWeight.Medium)
    Surface(shape=rounded) { Column(Modifier.fillMaxWidth().padding(horizontal=14.dp,vertical=5.dp),content=content) }
}

@Composable private fun Setting(label:String,value:String,click:(()->Unit)?=null){
    Row(Modifier.fillMaxWidth().heightIn(min=48.dp).then(if(click==null)Modifier else Modifier.clickable(onClick=click)),
        verticalAlignment=Alignment.CenterVertically) {
        Text(label,Modifier.weight(1f))
        Text(value+(if(click!=null)"  ›" else ""),Modifier.widthIn(max=185.dp),fontSize=14.sp,color=colors.onSurfaceVariant)
    }
}

@Composable private fun ColumnScope.Preferences(m:TransferModel) {
    var edit by remember { mutableStateOf("") }
    var dir by rememberSaveable { mutableStateOf(m.tree) }
    val ip=remember { runCatching {
        NetworkInterface.getNetworkInterfaces().toList().filter { it.isUp && !it.isLoopback }
            .flatMap { it.inetAddresses.toList() }.filterIsInstance<java.net.Inet4Address>().joinToString { it.hostAddress.orEmpty() }
    }.getOrDefault("").ifEmpty { "未连接" } }
    Heading("设置")
    Column(Modifier.weight(1f).verticalScroll(rememberScrollState()).padding(bottom=12.dp)){
        Section("常规"){
            Setting("设备名称",m.alias){ edit="设备名称" }
            Options("外观",listOf("跟随系统","浅色","深色"),m.theme){
                m.theme=it;m.prefs.edit().putInt("theme",it).apply()
            }
            Setting("后台接收",m.status)
        }
        Section("发送"){
            Options("清单视图",listOf("图文列表","缩略图网格"),if(m.grid)1 else 0){
                m.grid=it==1;m.prefs.edit().putBoolean("grid",m.grid).apply()
            }
        }
        Section("接收"){
            TreeButton(dir){dir=it}
            if(dir!=m.tree) Row {
                TextButton(onClick={dir=m.tree}){Text("取消")}
                TextButton(onClick={m.tree=dir;m.prefs.edit().putString("tree",dir).apply()}){Text("应用")}
            }
            Options("文件重名时",policies,m.policy){
                m.policy=it;m.prefs.edit().putInt("policy",it).apply()
            }
        }
        Section("网络"){
            Setting("局域网地址",ip)
            Setting("监听端口",m.port.toString()){edit="监听端口"}
        }
        Section("关于"){
            val app=LocalContext.current
            Setting("MiniSend",app.packageManager.getPackageInfo(app.packageName,0).versionName.orEmpty())
            Setting("开源项目","easonlee2004/minisend"){
                runCatching {app.startActivity(Intent(Intent.ACTION_VIEW,Uri.parse("https://github.com/easonlee2004/minisend")))}
            }
        }
    }
    if(edit.isNotBlank()){
        val name=edit=="设备名称"
        Edit(edit,if(name)m.alias else m.port.toString(),{edit=""}){ value ->
            val port=if(name)m.port else value.toIntOrNull()?:0
            if(port !in 1..65535 || name && value.length>48) false
            else {m.reconfigure(if(name)value else m.alias,port);true}
        }
    }
}
