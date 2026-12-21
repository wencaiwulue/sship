package dev.sship.app

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.List
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Terminal
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.navigation.NavType
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.rememberNavController
import androidx.navigation.navArgument
import dev.sship.app.ui.common.EditorMode
import dev.sship.app.ui.common.Routes
import dev.sship.app.ui.connect.ConnectScreen
import dev.sship.app.ui.logs.LogsScreen
import dev.sship.app.ui.profiles.ProfileEditorScreen
import dev.sship.app.ui.profiles.ProfilesScreen
import dev.sship.app.ui.settings.SettingsScreen
import dev.sship.app.ui.theme.SshipTheme
import dev.sship.app.requestLogFlush

class MainActivity : ComponentActivity() {
    private val notificationPermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        installLogFiles(applicationContext)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            notificationPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
        }

        setContent {
            SshipTheme {
                SshipApp()
            }
        }
    }

    override fun onPause() {
        // The app is going to the background: the system may stop the
        // process at any time, so ask the engine to write out the log lines
        // it is holding. The call only queues that request and returns at
        // once; it does not wait for the lines to reach the disk.
        requestLogFlush()
        super.onPause()
    }
}

private enum class Tab(val route: String, val labelRes: Int, val icon: ImageVector) {
    Connect(Routes.CONNECT, R.string.nav_connect, Icons.Filled.PlayArrow),
    Profiles(Routes.PROFILES, R.string.nav_profiles, Icons.Filled.List),
    Logs(Routes.LOGS, R.string.nav_logs, Icons.Filled.Terminal),
    Settings(Routes.SETTINGS, R.string.nav_settings, Icons.Filled.Settings),
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SshipApp() {
    val navController = rememberNavController()
    val context = LocalContext.current
    LaunchedEffect(Unit) { ProfilesStore.load(context) }
    val backStack by navController.currentBackStackEntryAsState()
    val currentRoute = backStack?.destination?.route
    val editorOpen = currentRoute == Routes.PROFILE_EDITOR

    fun openTab(route: String) {
        navController.navigate(route) {
            popUpTo(Routes.CONNECT) { saveState = true }
            launchSingleTop = true
            restoreState = true
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(title = { Text(stringResource(R.string.app_name)) })
        },
        bottomBar = {
            if (!editorOpen) {
                NavigationBar {
                    Tab.entries.forEach { tab ->
                        val label = stringResource(tab.labelRes)
                        NavigationBarItem(
                            selected = currentRoute == tab.route,
                            onClick = { openTab(tab.route) },
                            icon = { Icon(tab.icon, contentDescription = label) },
                            label = { Text(label) },
                        )
                    }
                }
            }
        },
    ) { padding ->
        NavHost(
            navController = navController,
            startDestination = Routes.CONNECT,
            modifier = Modifier.padding(padding),
        ) {
            composable(Routes.CONNECT) { ConnectScreen(openTab = ::openTab) }
            composable(Routes.PROFILES) {
                ProfilesScreen(openEditor = { mode, id -> navController.navigate(Routes.profileEditor(mode, id)) })
            }
            composable(
                Routes.PROFILE_EDITOR,
                arguments = listOf(
                    navArgument("mode") { type = NavType.StringType },
                    navArgument("id") { type = NavType.StringType },
                ),
            ) { entry ->
                val mode = if (entry.arguments?.getString("mode") == "new") EditorMode.NEW else EditorMode.EDIT
                ProfileEditorScreen(
                    mode = mode,
                    profileId = entry.arguments?.getString("id").orEmpty(),
                    onBack = { navController.popBackStack() },
                )
            }
            composable(Routes.LOGS) { LogsScreen() }
            composable(Routes.SETTINGS) { SettingsScreen() }
        }
    }
}
