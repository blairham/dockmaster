# Screenshots

Rendered by `make screenshots` on a daemon holding only the demo `shop`
project (`docs/demo/compose.yaml`); see [Development](../README.md#development).

## Containers

![dockmaster's containers view](images/containers.png)

## Help

**`?`** — every key the view takes, by section

![Help: every key the view takes](images/help.png)

## Healthcheck

**`H`** — a container's healthcheck, newest probe first

![A container's healthcheck, probe by probe](images/health.png)

## Logs

**`enter`** — the log, following, with a mark (`m`)

![Tailing a container's log](images/logs.png)

## Run a container

**`u`** on an image — `docker run` as a form

![Running a container from an image](images/run.png)

## Bulk marks

**`space`** — rows marked; `x`, `R` or `ctrl-d` act on all of them

![Two containers marked for a bulk action](images/marks.png)

## Volume browser

**`enter`** on a volume — its files, read through a read-only helper

![Browsing a volume's files](images/volume.png)
