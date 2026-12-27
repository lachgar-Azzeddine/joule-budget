# CPU package power of one i5-14500T: idle, normal use, load

Raw data behind [this comment](https://github.com/sustainable-computing-io/kepler/pull/2822#issuecomment-8107193576) on Kepler PR 2822.

One desktop machine: Intel Core i5-14500T (35 W, 20 threads), Proxmox VE 9.1, Linux 6.17, running VMs with Kubernetes. Power is RAPL package power, not power at the wall.

| File | Content |
|---|---|
| `normal-use-28d.csv` | 28 days with the VMs running, one row a minute |
| `idle-and-load-steps.csv` | VMs shut down, then CPU load added in steps |
| `analyze.py` | computes the estimates below, standard library only |

`normal-use-28d.csv` comes from Kepler, scraped every 15 seconds:

- `usage_reading`, `watts_reading`: one reading of the gauges a minute
- `usage_avg`, `watts_avg`: average of the gauge readings over the minute
- `watts_from_energy`: rate of the joules counter over the minute

`idle-and-load-steps.csv` was read directly from RAPL and `/proc/stat`, over 60 seconds (idle) or 20 seconds (load). Power goes above 35 W in the short load steps, and is about 35 W from 40% load up. The last three columns are the share of time in each C-state, as Linux reports it.

## Results

With the VMs shut down the package used 2.7 to 3.0 W. From normal use, the linear intercept depends on how the samples are averaged:

| Averaged over | One reading a minute | Gauge average | Energy counter |
|---|---|---|---|
| 1 minute | 5.8 W | 7.4 W | 9.3 W |
| 5 minutes | 5.9 W | 7.7 W | 8.9 W |
| 15 minutes | 5.5 W | 7.1 W | 7.8 W |
| 60 minutes | 4.7 W | 6.2 W | 6.8 W |

R² is between 0.20 and 0.47. CPU usage never went below 4.5%.
