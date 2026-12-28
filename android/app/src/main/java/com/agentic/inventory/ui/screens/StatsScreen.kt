package com.agentic.inventory.ui.screens

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.agentic.inventory.data.dto.CountByNameDto
import com.agentic.inventory.ui.components.SectionTitle
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.util.Format
import com.agentic.inventory.viewmodels.StatsViewModel

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun StatsScreen(viewModel: StatsViewModel) {
    val stats by viewModel.stats.collectAsStateWithLifecycle()
    val fromCache by viewModel.fromCache.collectAsStateWithLifecycle()
    val error by viewModel.error.collectAsStateWithLifecycle()
    val loading by viewModel.loading.collectAsStateWithLifecycle()

    LaunchedEffect(Unit) { viewModel.refresh() }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Stats") },
                actions = {
                    IconButton(onClick = { viewModel.refresh() }) {
                        Icon(Icons.Filled.Refresh, contentDescription = "Refresh stats")
                    }
                },
            )
        },
    ) { padding ->
        Column(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.lg)
        ) {
            if (fromCache) {
                Text(
                    "Server unreachable" +
                        (error?.let { " ($it)" } ?: "") +
                        " — these numbers come from the last synced " +
                        "library on this phone and may be out of date.",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.md))
            } else if (error != null) {
                Text(
                    if (stats == null) {
                        "Couldn't load stats: ${error!!}"
                    } else {
                        "Couldn't refresh stats (${error!!}) — showing " +
                            "the last loaded numbers."
                    },
                    color = MaterialTheme.colorScheme.error,
                )
                Spacer(Modifier.height(Spacing.md))
            }

            val s = stats
            if (s == null) {
                if (loading) {
                    CircularProgressIndicator()
                } else {
                    Text(
                        "No stats yet — check the server connection and refresh.",
                        style = MaterialTheme.typography.bodyLarge,
                    )
                }
            } else {
                Row(Modifier.fillMaxWidth()) {
                    StatCard(
                        label = "Items",
                        value = s.totalItems.toString(),
                        modifier = Modifier.weight(1f),
                    )
                    Spacer(Modifier.size(Spacing.md))
                    StatCard(
                        label = "On loan",
                        value = s.activeLoans.toString(),
                        modifier = Modifier.weight(1f),
                    )
                }
                Spacer(Modifier.height(Spacing.md))
                StatCard(
                    label = "Total purchase value",
                    value = Format.priceOrDash(s.totalValueCents),
                    modifier = Modifier.fillMaxWidth(),
                )

                if (s.byCategory.isNotEmpty()) {
                    SectionTitle("By category")
                    CountBars(s.byCategory)
                }
                if (s.byLocation.isNotEmpty()) {
                    SectionTitle("By location")
                    CountBars(s.byLocation)
                }
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }
}

@Composable
private fun StatCard(label: String, value: String, modifier: Modifier = Modifier) {
    Card(
        shape = RoundedCornerShape(20.dp),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surface),
        elevation = CardDefaults.cardElevation(defaultElevation = 2.dp),
        modifier = modifier.semantics { contentDescription = "$label: $value" },
    ) {
        Column(Modifier.padding(Spacing.lg)) {
            Text(
                value,
                style = MaterialTheme.typography.headlineMedium,
                color = MaterialTheme.colorScheme.primary,
            )
            Text(
                label,
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

/** Simple proportional bars — no chart library needed. */
@Composable
private fun CountBars(rows: List<CountByNameDto>) {
    val max = rows.maxOfOrNull { it.count }?.coerceAtLeast(1) ?: 1
    Column {
        rows.forEach { row ->
            Row(
                Modifier
                    .fillMaxWidth()
                    .padding(vertical = 6.dp)
                    .semantics { contentDescription = "${row.name}: ${row.count}" },
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    row.name,
                    style = MaterialTheme.typography.bodyLarge,
                    modifier = Modifier.weight(0.34f),
                    maxLines = 1,
                )
                Box(
                    Modifier
                        .weight(0.52f)
                        .height(18.dp)
                        .clip(RoundedCornerShape(9.dp))
                        .background(MaterialTheme.colorScheme.surfaceVariant)
                ) {
                    Box(
                        Modifier
                            .fillMaxHeight()
                            .fillMaxWidth(row.count.toFloat() / max.toFloat())
                            .clip(RoundedCornerShape(9.dp))
                            .background(MaterialTheme.colorScheme.secondary)
                    )
                }
                Text(
                    row.count.toString(),
                    style = MaterialTheme.typography.labelLarge,
                    modifier = Modifier
                        .weight(0.14f)
                        .padding(start = Spacing.sm),
                )
            }
        }
    }
}
