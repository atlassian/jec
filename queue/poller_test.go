package queue

import (
	"bytes"
	"encoding/json"
	"io/ioutil"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/atlassian/jec/conf"
	"github.com/atlassian/jec/retryer"
	"github.com/atlassian/jec/worker_pool"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

var mockPollerConf = &conf.PollerConf{
	PollingWaitIntervalInMillis: pollingWaitIntervalInMillis,
}

func newPollerTest() *poller {
	return &poller{
		quit:        make(chan struct{}),
		wakeUp:      make(chan struct{}),
		isRunning:   false,
		isRunningWg: &sync.WaitGroup{},
		startStopMu: &sync.Mutex{},
		conf: &conf.Configuration{
			ApiKey:               mockApiKey,
			BaseUrl:              mockBaseUrl,
			PollerConf:           *mockPollerConf,
			ActionSpecifications: mockActionSpecs,
		},
		channelId:          mockChannelId,
		workerPool:         NewMockWorkerPool(),
		messageHandler:     NewMockMessageHandler(),
		retryer:            &retryer.Retryer{},
		queueMessageLogrus: &logrus.Logger{},
		tracker:            newMessageTracker(),
	}
}

func mockFetchMessages(messages []*Message, err error) func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
	return func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if err != nil {
			return nil, err
		}
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}
}

func TestFetchMessagesHTTPError(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		message    string
	}{
		{
			name:       "incompatible channel",
			statusCode: http.StatusUnprocessableEntity,
			body:       `{"message":"IncompatibleChannelException: JEC channel version should be V2!","took":0.002,"requestId":"test-request-id"}`,
			message:    "IncompatibleChannelException: JEC channel version should be V2!",
		},
		{
			name:       "unauthorized",
			statusCode: http.StatusUnauthorized,
			body:       `{"message":"Could not authenticate"}`,
			message:    "Could not authenticate",
		},
		{
			name:       "malformed JSON",
			statusCode: http.StatusUnprocessableEntity,
			body:       `{"message":"IncompatibleChannelException:`,
			message:    `{"message":"IncompatibleChannelException:`,
		},
		{
			name:       "non-string message",
			statusCode: http.StatusUnprocessableEntity,
			body:       `{"message":422}`,
			message:    `{"message":422}`,
		},
		{
			name:       "empty message",
			statusCode: http.StatusUnprocessableEntity,
			body:       `{"message":"","requestId":"test-request-id"}`,
			message:    `{"message":"","requestId":"test-request-id"}`,
		},
		{
			name:       "missing message",
			statusCode: http.StatusUnprocessableEntity,
			body:       `{}`,
			message:    `{}`,
		},
		{
			name:       "body is not JSON",
			statusCode: http.StatusBadGateway,
			body:       `<html>Bad Gateway</html>`,
			message:    `<html>Bad Gateway</html>`,
		},
		{
			name:       "empty body",
			statusCode: http.StatusUnprocessableEntity,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			poller := newPollerTest()
			status := strconv.Itoa(tt.statusCode) + " " + http.StatusText(tt.statusCode)
			poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tt.statusCode,
					Status:     status,
					Body:       ioutil.NopCloser(bytes.NewBufferString(tt.body)),
				}, nil
			}

			messages, err := poller.fetchMessages()
			assert.Nil(t, messages)
			if !assert.Error(t, err) {
				return
			}
			assert.Equal(t, "Failed to fetch messages from channel["+poller.channelId+"], status: "+status+", message: "+tt.message, err.Error())
		})
	}
}

func TestFetchMessagesChannelNotFound(t *testing.T) {
	poller := newPollerTest()
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Status:     "404 Not Found",
			Body: ioutil.NopCloser(bytes.NewBufferString(
				`{"message":"ChannelDoesNotExistException: JEC channel does not exist!","took":0.015,"requestId":"test-request-id"}`)),
		}, nil
	}

	messages, err := poller.fetchMessages()
	assert.Nil(t, messages)
	if !assert.Error(t, err) {
		return
	}
	assert.Equal(t, errChannelNotFound, errors.Cause(err))
	assert.Equal(t, "Failed to fetch messages from channel["+poller.channelId+"], status: 404 Not Found, message: ChannelDoesNotExistException: JEC channel does not exist!: channel does not exist", err.Error())
}

func TestPollLogsMessageOfFetchError(t *testing.T) {
	poller := newPollerTest()
	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusUnprocessableEntity,
			Status:     "422 Unprocessable Entity",
			Body: ioutil.NopCloser(bytes.NewBufferString(
				`{"message":"IncompatibleChannelException: JEC channel version should be V2!","requestId":"test-request-id"}`)),
		}, nil
	}

	var output bytes.Buffer
	logger := logrus.StandardLogger()
	originalOutput := logger.Out
	defer logger.SetOutput(originalOutput)
	logger.SetOutput(&output)

	assert.True(t, poller.poll())
	assert.Contains(t, output.String(), "Poller["+poller.channelId+"] could not fetch messages: Failed to fetch messages from channel["+poller.channelId+"], status: 422 Unprocessable Entity, message: IncompatibleChannelException: JEC channel version should be V2!")
	assert.NotContains(t, output.String(), "requestId")
}

func TestStartAndStopPolling(t *testing.T) {

	poller := newPollerTest()

	err := poller.Start()
	assert.Nil(t, err)
	assert.Equal(t, true, poller.isRunning)

	err = poller.Start()
	assert.NotNil(t, err)
	assert.Equal(t, "Poller is already running.", err.Error())
	assert.Equal(t, true, poller.isRunning)

	err = poller.Stop()
	assert.Nil(t, err)
	assert.Equal(t, false, poller.isRunning)
}

func TestStopPollingNonPollingState(t *testing.T) {

	poller := newPollerTest()

	err := poller.Stop()
	assert.NotNil(t, err)
	assert.Equal(t, "Poller is not running.", err.Error())
}

// TestPollWithNoAvailableWorker removed - no longer checks available workers before fetching

func TestPollWithNoAvailableWorker(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 0
	}

	shouldWait := poller.poll()
	assert.True(t, shouldWait)
}

func TestPollWithReceiveError(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}
	poller.retryer.DoFunc = mockFetchMessages(nil, errors.New(""))

	shouldWait := poller.poll()
	assert.True(t, shouldWait)
}

func TestPollZeroMessage(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}
	poller.retryer.DoFunc = mockFetchMessages([]*Message{}, nil)

	logrus.SetLevel(logrus.DebugLevel)
	shouldWait := poller.poll()
	assert.True(t, shouldWait)
}

func TestPollMaxMessage(t *testing.T) {

	poller := newPollerTest()

	expected := int64(4)

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return int32(expected)
	}

	messages := make([]*Message, expected)
	for i := int64(0); i < expected; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(i, 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(i, 10),
			Body:          "body",
		}
	}

	deleteCallCount := 0
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			deleteCallCount++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       ioutil.NopCloser(bytes.NewReader([]byte(""))),
			}, nil
		}
		// Fetch messages
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		return true, nil
	}

	shouldWait := poller.poll()
	assert.True(t, shouldWait)
	assert.Equal(t, int(expected), submitCount)
	assert.Equal(t, 1, deleteCallCount) // All messages submitted, so delete should be called
}

func TestPollFetchAllMessages(t *testing.T) {

	poller := newPollerTest()

	availableWorkerCount := int64(12)

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return int32(availableWorkerCount)
	}

	// API returns more messages - poller should fetch all (no capping)
	messageCount := 20
	messages := make([]*Message, messageCount)
	for i := 0; i < messageCount; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(int64(i), 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(int64(i), 10),
			Body:          "body",
		}
	}

	deleteCallCount := 0
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			deleteCallCount++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       ioutil.NopCloser(bytes.NewReader([]byte(""))),
			}, nil
		}
		// Fetch messages
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		return true, nil
	}

	shouldWait := poller.poll()
	assert.True(t, shouldWait)
	assert.Equal(t, messageCount, submitCount) // All messages should be submitted
	assert.Equal(t, 1, deleteCallCount)        // Delete should be called
}

func TestPollMessageSubmitFail(t *testing.T) {

	poller := newPollerTest()

	expected := int64(4)

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return int32(expected)
	}

	messages := make([]*Message, expected)
	for i := int64(0); i < expected; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(i, 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(i, 10),
			Body:          "body",
		}
	}
	poller.retryer.DoFunc = mockFetchMessages(messages, nil)

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		return false, nil
	}

	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, int(expected), submitCount)
}

func TestPollMessageSubmitError(t *testing.T) {

	poller := newPollerTest()

	expected := int64(5)

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return int32(expected)
	}

	messages := make([]*Message, expected)
	for i := int64(0); i < expected; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(i, 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(i, 10),
			Body:          "body",
		}
	}
	poller.retryer.DoFunc = mockFetchMessages(messages, nil)

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		return false, errors.New("Submit Error")
	}

	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 1, submitCount)
}

func TestPollMessageSubmitSuccess(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 5
	}

	messages := make([]*Message, 5)
	for i := 0; i < 5; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(int64(i), 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(int64(i), 10),
			Body:          "body",
		}
	}

	deleteCallCount := 0
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			deleteCallCount++
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Body:       ioutil.NopCloser(bytes.NewReader([]byte(""))),
			}, nil
		}
		// Fetch messages
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}

	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		return true, nil
	}

	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 1, deleteCallCount) // All submitted, delete should be called
}

func TestPollWithDedup(t *testing.T) {

	poller := newPollerTest()

	// Pre-populate tracker with one already-processed message
	poller.tracker.put("0", "handle-0")
	poller.tracker.MarkProcessed("0")

	// Fetch 3 messages, where message 0 is already processed
	messages := make([]*Message, 3)
	for i := 0; i < 3; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(int64(i), 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(int64(i), 10),
			Body:          "body",
		}
	}

	deleteCallCount := 0
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			deleteCallCount++
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Body:       ioutil.NopCloser(bytes.NewReader([]byte(""))),
			}, nil
		}
		// Fetch messages
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		return true, nil
	}

	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 2, submitCount) // Only 2 messages submitted (0 was skipped)
	assert.Equal(t, 1, deleteCallCount)
}

func TestPollAllSubmittedDeleteSuccess(t *testing.T) {

	poller := newPollerTest()

	messages := make([]*Message, 3)
	for i := 0; i < 3; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(int64(i), 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(int64(i), 10),
			Body:          "body",
		}
	}

	deleteCallCount := 0
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			deleteCallCount++
			// Verify the tracker has messages before delete
			assert.Equal(t, 3, len(poller.tracker.messages))
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Body:       ioutil.NopCloser(bytes.NewReader([]byte(""))),
			}, nil
		}
		// Fetch messages
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		return true, nil
	}

	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 3, submitCount)
	assert.Equal(t, 1, deleteCallCount)
	assert.Equal(t, 0, len(poller.tracker.messages)) // Registrator should be reset
}

func TestPollAllSubmittedDeleteFailure(t *testing.T) {

	poller := newPollerTest()

	messages := make([]*Message, 2)
	for i := 0; i < 2; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(int64(i), 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(int64(i), 10),
			Body:          "body",
		}
	}

	deleteCallCount := 0
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			deleteCallCount++
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       ioutil.NopCloser(bytes.NewReader([]byte("Delete failed"))),
			}, nil
		}
		// Fetch messages
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		return true, nil
	}

	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 1, deleteCallCount)
	assert.Equal(t, 2, len(poller.tracker.messages)) // Registrator should NOT be reset on delete failure
}

func TestPollPartialSubmitNoDelete(t *testing.T) {

	poller := newPollerTest()

	messages := make([]*Message, 3)
	for i := 0; i < 3; i++ {
		messages[i] = &Message{
			Id:            strconv.FormatInt(int64(i), 10),
			ReceiptHandle: "handle-" + strconv.FormatInt(int64(i), 10),
			Body:          "body",
		}
	}
	poller.retryer.DoFunc = mockFetchMessages(messages, nil)

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		if submitCount < 3 {
			return true, nil
		}
		// Last one rejected
		return false, nil
	}

	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 3, submitCount)
	// Not all submitted, delete should not be called (tracker should still have messages)
	assert.Equal(t, 3, len(poller.tracker.messages)) // All 3 are tracked, but only 2 are processed
	// Verify that only 2 are marked as processed
	processedCount := 0
	for _, msg := range poller.tracker.messages {
		if msg.processed {
			processedCount++
		}
	}
	assert.Equal(t, 2, processedCount)
}

// mockMessagesApi serves the batches in order, one per fetch, and records the bodies of the delete requests.
// deleteStatuses holds the status of each delete request in order; the last one is repeated.
func mockMessagesApi(batches [][]*Message, deleteStatuses []int, deleteRequests *[]deleteMessagesRequest) func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
	fetchCount := 0
	deleteCount := 0
	return func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			payload, _ := ioutil.ReadAll(request.Body)
			deleteRequest := deleteMessagesRequest{}
			_ = json.Unmarshal(payload, &deleteRequest)
			*deleteRequests = append(*deleteRequests, deleteRequest)

			status := deleteStatuses[len(deleteStatuses)-1]
			if deleteCount < len(deleteStatuses) {
				status = deleteStatuses[deleteCount]
			}
			deleteCount++
			return &http.Response{
				StatusCode: status,
				Body:       ioutil.NopCloser(bytes.NewReader([]byte(""))),
			}, nil
		}

		messages := batches[len(batches)-1]
		if fetchCount < len(batches) {
			messages = batches[fetchCount]
		}
		fetchCount++
		body, _ := json.Marshal(MessageResponse{ChannelId: mockChannelId, Messages: messages})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}
}

func TestPollAcknowledgesRedeliveredMessageWithNewHandle(t *testing.T) {

	poller := newPollerTest()

	// The acknowledgement of the first delivery fails, then the message is delivered again with a new handle.
	var deleteRequests []deleteMessagesRequest
	poller.retryer.DoFunc = mockMessagesApi(
		[][]*Message{
			{{Id: "0", ReceiptHandle: "handle-old", Body: "body"}},
			{{Id: "0", ReceiptHandle: "handle-new", Body: "body"}},
		},
		[]int{http.StatusInternalServerError, http.StatusNoContent},
		&deleteRequests,
	)

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	submitCount := 0
	poller.workerPool.(*MockWorkerPool).SubmitFunc = func(job worker_pool.Job) (bool, error) {
		submitCount++
		return true, nil
	}

	poller.poll()
	poller.poll()

	assert.Equal(t, 1, submitCount) // The redelivered message is not run again
	assert.Equal(t, 2, len(deleteRequests))
	assert.Equal(t, []deleteMessageEntry{{MessageId: "0", MessageHandle: "handle-old"}}, deleteRequests[0].Messages)
	assert.Equal(t, []deleteMessageEntry{{MessageId: "0", MessageHandle: "handle-new"}}, deleteRequests[1].Messages)
	assert.Equal(t, 0, len(poller.tracker.messages))
}

// mockChannelApi answers a fetch with 404 for every channel except currentChannelId,
// and an authenticate request with currentChannelId.
func mockChannelApi(currentChannelId string, authenticateCount *int, fetchedUrls *[]string) func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
	return func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if strings.HasSuffix(request.URL.Path, authenticatePath) {
			*authenticateCount++
			body, _ := json.Marshal(authenticateResponse{ChannelId: currentChannelId})
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       ioutil.NopCloser(bytes.NewReader(body)),
			}, nil
		}

		*fetchedUrls = append(*fetchedUrls, request.URL.Path)
		if !strings.HasSuffix(request.URL.Path, messagesPath+currentChannelId) {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Status:     "404 Not Found",
				Body:       ioutil.NopCloser(bytes.NewReader([]byte(`{"message":"ChannelDoesNotExistException: JEC channel does not exist!"}`))),
			}, nil
		}
		body, _ := json.Marshal(MessageResponse{ChannelId: currentChannelId, Messages: []*Message{}})
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       ioutil.NopCloser(bytes.NewReader(body)),
		}, nil
	}
}

func TestPollSwitchesToNewChannelWhenChannelDoesNotExist(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	// A message of the old channel is waiting to be acknowledged
	poller.tracker.put("0", "handle-0")
	poller.tracker.MarkProcessed("0")

	newChannelId := "newChannelId"
	authenticateCount := 0
	var fetchedUrls []string
	poller.retryer.DoFunc = mockChannelApi(newChannelId, &authenticateCount, &fetchedUrls)

	// The fetch finds out that the channel does not exist
	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 0, authenticateCount)
	assert.Equal(t, mockChannelId, poller.ChannelId())

	// The next poll only asks for the channel of the API key
	shouldWait = poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 1, authenticateCount)
	assert.Equal(t, 1, len(fetchedUrls))
	assert.Equal(t, newChannelId, poller.ChannelId())
	assert.Equal(t, 0, len(poller.tracker.messages)) // Messages of the old channel are forgotten

	// Messages are fetched from the new channel afterwards
	shouldWait = poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 1, authenticateCount)
	assert.Equal(t, 2, len(fetchedUrls))
	assert.True(t, strings.HasSuffix(fetchedUrls[0], messagesPath+mockChannelId))
	assert.True(t, strings.HasSuffix(fetchedUrls[1], messagesPath+newChannelId))
}

func TestPollOnlyAsksForChannelWhileChannelDoesNotExist(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	// The channel is gone and the API key has no other channel yet
	authenticateCount := 0
	var fetchedUrls []string
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if strings.HasSuffix(request.URL.Path, authenticatePath) {
			authenticateCount++
			return nil, errors.New("authenticate error")
		}
		return mockChannelApi("otherChannelId", &authenticateCount, &fetchedUrls)(r, request)
	}

	poller.poll()
	poller.poll()
	poller.poll()

	// Messages are fetched once, then only the channel is asked on each poll
	assert.Equal(t, 1, len(fetchedUrls))
	assert.Equal(t, 2, authenticateCount)
	assert.Equal(t, mockChannelId, poller.ChannelId())
}

func TestPollFetchesAgainWhenChannelOfApiKeyIsTheSame(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	poller.tracker.put("0", "handle-0")
	poller.channelNotFound = true

	authenticateCount := 0
	var fetchedUrls []string
	poller.retryer.DoFunc = mockChannelApi(mockChannelId, &authenticateCount, &fetchedUrls)

	poller.poll()

	assert.Equal(t, 1, authenticateCount)
	assert.Equal(t, 0, len(fetchedUrls))
	assert.Equal(t, mockChannelId, poller.ChannelId())
	assert.Equal(t, 1, len(poller.tracker.messages)) // Messages of the channel are kept

	poller.poll()

	assert.Equal(t, 1, authenticateCount)
	assert.Equal(t, 1, len(fetchedUrls))
}

func TestPollDoesNotRefreshChannelOnOtherErrors(t *testing.T) {

	poller := newPollerTest()

	poller.workerPool.(*MockWorkerPool).NumberOfAvailableWorkerFunc = func() int32 {
		return 1
	}

	authenticateCount := 0
	poller.retryer.DoFunc = func(r *retryer.Retryer, request *retryer.Request) (*http.Response, error) {
		if strings.HasSuffix(request.URL.Path, authenticatePath) {
			authenticateCount++
		}
		return &http.Response{
			StatusCode: http.StatusUnprocessableEntity,
			Status:     "422 Unprocessable Entity",
			Body:       ioutil.NopCloser(bytes.NewReader([]byte(`{"message":"IncompatibleChannelException: JEC channel version should be V2!"}`))),
		}, nil
	}

	poller.poll()
	shouldWait := poller.poll()

	assert.True(t, shouldWait)
	assert.Equal(t, 0, authenticateCount)
	assert.Equal(t, mockChannelId, poller.ChannelId())
}

// Mock Poller
type MockPoller struct {
	StartPollingFunc func() error
	StopPollingFunc  func() error
	ChannelIdFunc    func() string
}

func NewMockPoller() Poller {
	return &MockPoller{}
}

func NewMockPollerForQueueProcessor(workerPool worker_pool.WorkerPool,
	messageHandler MessageHandler, conf *conf.Configuration, channelId string) Poller {
	return NewMockPoller()
}

func (p *MockPoller) Start() error {
	if p.StartPollingFunc != nil {
		return p.StartPollingFunc()
	}
	return nil
}

func (p *MockPoller) Stop() error {
	if p.StopPollingFunc != nil {
		return p.StopPollingFunc()
	}
	return nil
}

func (p *MockPoller) ChannelId() string {
	if p.ChannelIdFunc != nil {
		return p.ChannelIdFunc()
	}
	return mockChannelId
}
