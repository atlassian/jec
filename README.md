# JIRA EDGE CONNECTOR

[![Atlassian license](https://img.shields.io/badge/license-Apache%202.0-blue.svg?style=flat-square)](LICENSE)
[![Build Status](https://github.com/atlassian/jec/workflows/test/badge.svg?branch=master)](https://github.com/atlassian/jec/actions?query=workflow%3Atest)
[![Coverage Status](https://coveralls.io/repos/github/atlassian/jec/badge.svg?branch=master)](https://coveralls.io/github/atlassian/jec?branch=master)
[![Go Report Card](https://goreportcard.com/badge/github.com/atlassian/jec)](https://goreportcard.com/report/github.com/atlassian/jec)
[![GoDoc](https://godoc.org/github.com/atlassian/jec?status.svg)](https://godoc.org/github.com/atlassian/jec)
[![PRs Welcome](https://img.shields.io/badge/PRs-welcome-brightgreen.svg?style=flat-square)](CONTRIBUTING.md)


Jira Edge Connector (JEC) is a lightweight application that provides:

* Jira Service Management integration for systems that don't need the inbound internet
* Ability to run executables and scripts triggered by Jira Service Management
* Deployment on-premises or in the customer’s cloud environment

JEC integrates with a number of monitoring and ITSM tools, allowing Jira Service Management to send actions back to keep various toolsets in sync across the organization. JEC also hosts custom scripts that can be executed remotely.

#### Supported Script Technologies

JEC includes support for running Groovy, Python and Go scripts, along with any .sh shell script or executable.

JEC supports environment variables, arguments, and flags that are passed to scripts. These can be set globally for all scripts or locally on a per script basis. Stderr and stdout options are also available.

#### Support for Git

JEC provides the ability to retrieve files from Git.

Configuration files for JEC can be maintained in Git to ensure version control. Likewise, scripts and credentials can be kept in Git and retrieved when needed so that credentials are not stored locally.

## JEC v2

JEC Client version 2.x (JEC v2) moves JEC onto Atlassian's next-generation cloud architecture. The client no longer reads actions from Amazon SQS queues. It fetches them from Jira Service Management over HTTPS instead.

Your API key, configuration file, action mappings, and scripts remain unchanged. What changes is how the client talks to Atlassian, and each JEC channel has to be migrated from version 1 to version 2 before a v2 client receives its actions.

For Jira Service Management customers, JEC v1 stops delivering actions on June 30, 2027. Migrate your channels before then.

### What changed

| | JEC v1 (1.x) | JEC v2 (2.x) |
| --- | --- | --- |
| Receiving actions | Gets temporary AWS credentials from Jira Service Management, then polls a regional Amazon SQS queue directly | Polls the Jira Service Management API for the channel's messages |
| Startup request | `GET /jsm/ops/jec/v1/credentials` | `GET /jsm/ops/jec/v2/authenticate`, which returns the channel the API key belongs to |
| Message requests | SQS `ReceiveMessage` and `DeleteMessage` | `GET` and `DELETE /jsm/ops/jec/v2/messages/channel/<channelId>` |
| Outbound network access | `baseUrl` and the Amazon SQS endpoints | `baseUrl` only |
| Delivery | A message is deleted from the queue before its script runs | Messages are acknowledged in a batch after they are handed to the worker pool. A message that is not acknowledged is delivered again |
| Polling interval | Defaults to 100 ms | Defaults to 1000 ms, which is also the minimum |
| Queue message log | `jecQueueMessages-<region>-<pid>.log` | `jecQueueMessages-<channelId>-<pid>.log` |

Because v2 can deliver a message again, for example when the client restarts before it acknowledges a batch, write scripts so that running the same action twice is safe.

### What stayed the same

* The API key. A v2 client authenticates with the same key as the v1 client, sent as `Authorization: GenieKey <apiKey>`.
* `baseUrl`, `actionMappings`, global and per-action flags, arguments and environment variables.
* Scripts and the `-payload` argument they receive.
* Reading configuration and scripts from a local drive or from Git.
* Reporting action results back to Jira Service Management.
* The `-jec-metrics` flag and the location of the JEC log file.

### Configuration changes

An existing v1 configuration file works with a v2 client without edits. These fields are no longer used and are ignored if present:

* `pollerConf.visibilityTimeoutInSeconds`
* `pollerConf.maxNumberOfMessages`
* `poolConf.queueSize`

`pollerConf.pollingWaitIntervalInMillis` is still read. A value of 1000 or lower is replaced with 1000.

### Migrating from v1 to v2

A channel sends its actions to one client at a time: the v1 client until the channel is migrated, and the v2 client afterwards. Running both clients side by side does not run a script twice.

1. Install JEC Client 2.x on the server next to the 1.x client, and configure it with the same API key, configuration and scripts.
2. Run the v2 client alongside the v1 client. Give each a different `-jec-metrics` port.
3. Until the channel is migrated, the v2 client receives no actions and logs `JEC channel version should be v2!` on each poll. This is expected. The client still contacts Atlassian, and the channel shows **V2 client ready** once it has done so.
4. A Jira admin opens **JEC Migration Hub** under **Operations** in Jira admin settings, checks that the channel shows **V2 client ready**, and migrates it.
5. Trigger the automation rule or integration, and confirm in the v2 client log that the action ran.
6. Stop the v1 client only after every channel it serves has been migrated or removed.

Migrating a channel can't be undone. Keep the v2 client running after a channel is migrated: from then on, it is the only client that receives the channel's actions, and actions that are not collected within about 15 minutes are lost.

## Installation

### Environment Variables

#### Prerequisites

For setting configuration file properties such as location and path:

* First, you should set some environment variables for the locate configuration file.
  There are two options here, you can get the configuration file from a local drive or by using git.

For reading configuration files from a local drive:

* Set `JEC_CONF_SOURCE_TYPE` and `JEC_CONF_LOCAL_FILEPATH` variables.

From reading configuration files from a git repository:

* Set `JEC_CONF_SOURCE_TYPE`, `JEC_CONF_GIT_URL`, `JEC_CONF_GIT_FILEPATH`, `JEC_CONF_GIT_PRIVATE_KEY_FILEPATH`, and `JEC_CONF_GIT_PASSPHRASE` variables.

```If you are using a public repository, you should use an https format of a git url and you do not need to set private key and passphrase.```

For more information, you can visit [JEC documentation page]() // TODO: Add link
### Flag
Prometheus default metrics can be grabbed from `http://localhost:<port-number>/metrics`

To run multiple JEC in the same environment, -jec-metrics flag should be set as distinct port number values.
`-jec-metrics <port-number>`

### Logs
JEC log file is located:

* On Windows: `var/log/jec/jec<pid>.log`
* On Linux: `/var/log/jec/jec<pid>.log`
* At the end of the file name of the log, there is program identifier (pid) to identify which process is running.

### Configuration File
JEC supports json and yaml file extension with fields.

For definition of all fields which should be provided in configuration file, you can visit [JEC documentation page]() // TODO: Add link

## Usage

You can run executable that you build according the building JEC executables section.
```
JEC_CONF_SOURCE_TYPE=LOCAL JEC_CONF_LOCAL_FILEPATH=$JEC_FILE_PATH ./main
```
Also you can run JEC by using Docker. For more information, please visit [documentation]() // TODO: Add link

## Tests

You can run tests with `go test`

## Contributions

Contributions to JEC are welcome! Please see [CONTRIBUTING.md](CONTRIBUTING.md) for details.

## License

Copyright (c) 2023 Atlassian US., Inc.
Apache 2.0 licensed, see [LICENSE](LICENSE) file.

<br/>

[![With â¤ï¸ from Atlassian](https://raw.githubusercontent.com/atlassian-internal/oss-assets/master/banner-with-thanks-light.png)](https://www.atlassian.com)