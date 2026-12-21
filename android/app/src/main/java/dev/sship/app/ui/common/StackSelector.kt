package dev.sship.app.ui.common

import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExposedDropdownMenuBox
import androidx.compose.material3.ExposedDropdownMenuDefaults
import androidx.compose.material3.MenuAnchorType
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource

// StackSelector is a compact dropdown for the VPN IP version: dual / ipv4
// only / ipv6 only. A dropdown keeps the row single-line on a phone screen
// (three FilterChips overflowed) while staying self-explanatory.
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun StackSelector(selected: String, onSelect: (String) -> Unit) {
    val options = listOf("dual", "ipv4", "ipv6")
    // The option values are stored in the profile; only their labels are localized.
    @Composable
    fun labelOf(value: String) = when (value) {
        "ipv4" -> stringResource(dev.sship.app.R.string.ip_ipv4_only)
        "ipv6" -> stringResource(dev.sship.app.R.string.ip_ipv6_only)
        else -> stringResource(dev.sship.app.R.string.ip_dual)
    }

    var expanded by remember { mutableStateOf(false) }

    ExposedDropdownMenuBox(
        expanded = expanded,
        onExpandedChange = { expanded = it },
        modifier = Modifier.fillMaxWidth(),
    ) {
        OutlinedTextField(
            value = labelOf(selected),
            onValueChange = {},
            readOnly = true,
            label = { Text(stringResource(dev.sship.app.R.string.ip_version)) },
            trailingIcon = { ExposedDropdownMenuDefaults.TrailingIcon(expanded = expanded) },
            modifier = Modifier
                .fillMaxWidth()
                .menuAnchor(MenuAnchorType.PrimaryNotEditable),
        )
        ExposedDropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            options.forEach { value ->
                DropdownMenuItem(
                    text = { Text(labelOf(value)) },
                    onClick = {
                        onSelect(value)
                        expanded = false
                    },
                )
            }
        }
    }
}
