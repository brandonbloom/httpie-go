package httpie

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"os"

	"github.com/brandonbloom/httpie-go/exchange"
	"github.com/brandonbloom/httpie-go/flags"
	"github.com/brandonbloom/httpie-go/input"
	"github.com/brandonbloom/httpie-go/output"
	"github.com/pkg/errors"
)

type Options struct {
	// Transport is applied to the underlying HTTP client. Use to mock or
	// intercept network traffic.  If nil, http.DefaultTransport will be cloned.
	Transport http.RoundTripper
	// Stdin is used for request body input. If nil, os.Stdin is used.
	Stdin io.Reader
	// Stdout receives response output. If nil, os.Stdout is used.
	Stdout io.Writer
	// Stderr receives usage and informational output. If nil, os.Stderr is used.
	Stderr io.Writer
}

func Main(options *Options) error {
	if err := Run(os.Args, options); err != nil {
		if exitErr, ok := err.(*ExitError); ok {
			os.Exit(exitErr.Code)
		}
		return err
	}
	return nil
}

// ExitError is returned by Run when --check-status is set and the response
// status code indicates an error. Callers can inspect Code to decide how to
// handle it instead of the process exiting.
type ExitError struct {
	Code int
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("exit status %d", e.Code)
}

// Run is the lower-level entry point. It accepts explicit args, including
// argv[0] program name. It never calls os.Exit; --check-status failures are
// returned as *ExitError.
func Run(args []string, options *Options) error {
	if options == nil {
		options = &Options{}
	}
	stdin := options.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stdout := options.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := options.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	// Parse flags
	parser := flags.Parser{
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	}
	result, err := parser.Parse(args)
	if err != nil {
		return err
	}
	if result.Done {
		return nil
	}
	inputOptions := result.OptionSet.InputOptions
	exchangeOptions := result.OptionSet.ExchangeOptions
	exchangeOptions.Transport = options.Transport
	outputOptions := result.OptionSet.OutputOptions

	// Parse positional arguments
	in, err := input.ParseArgs(result.Args, stdin, &inputOptions)
	if _, ok := errors.Cause(err).(*input.UsageError); ok {
		result.Usage.PrintUsage(stderr)
		return err
	}
	if err != nil {
		return err
	}

	// Send request and receive response
	status, err := exchangeAndPrint(stdout, in, &exchangeOptions, &outputOptions)
	if err != nil {
		return err
	}

	if exchangeOptions.CheckStatus {
		if code := getExitStatus(status); code != 0 {
			return &ExitError{Code: code}
		}
	}

	return nil
}

func getExitStatus(statusCode int) int {
	if 300 <= statusCode && statusCode < 600 {
		return statusCode / 100
	}
	return 0
}

// Exchange sends the request and writes the formatted response to os.Stdout.
func Exchange(in *input.Input, exchangeOptions *exchange.Options, outputOptions *output.Options) (int, error) {
	return exchangeAndPrint(os.Stdout, in, exchangeOptions, outputOptions)
}

func exchangeAndPrint(w io.Writer, in *input.Input, exchangeOptions *exchange.Options, outputOptions *output.Options) (int, error) {
	// Prepare printer
	writer := bufio.NewWriter(w)
	defer writer.Flush()
	printer := output.NewPrinter(writer, outputOptions)

	// Build HTTP request
	request, err := exchange.BuildHTTPRequest(in, exchangeOptions)
	if err != nil {
		return -1, err
	}

	// Print HTTP request
	if outputOptions.PrintRequestHeader || outputOptions.PrintRequestBody {
		// `request` does not contain HTTP headers that HttpClient.Do adds.
		// We can get these headers by DumpRequestOut and ReadRequest.
		dump, err := httputil.DumpRequestOut(request, true)
		if err != nil {
			return -1, err // should not happen
		}
		r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(dump)))
		if err != nil {
			return -1, err // should not happen
		}
		defer r.Body.Close()

		// ReadRequest deletes Host header. We must restore it.
		if request.Host != "" {
			r.Header.Set("Host", request.Host)
		} else {
			r.Header.Set("Host", request.URL.Host)
		}

		if outputOptions.PrintRequestHeader {
			if err := printer.PrintRequestLine(r); err != nil {
				return -1, err
			}
			if err := printer.PrintHeader(r.Header); err != nil {
				return -1, err
			}
		}
		if outputOptions.PrintRequestBody {
			if err := printer.PrintBody(r.Body, r.Header.Get("Content-Type")); err != nil {
				return -1, err
			}
		}
		fmt.Fprintln(writer)
		writer.Flush()
	}

	// Send HTTP request and receive HTTP request
	httpClient, err := exchange.BuildHTTPClient(exchangeOptions)
	if err != nil {
		return -1, err
	}
	resp, err := httpClient.Do(request)
	if err != nil {
		return -1, errors.Wrap(err, "sending HTTP request")
	}
	defer resp.Body.Close()

	if outputOptions.PrintResponseHeader {
		if err := printer.PrintStatusLine(resp.Proto, resp.Status, resp.StatusCode); err != nil {
			return -1, err
		}
		if err := printer.PrintHeader(resp.Header); err != nil {
			return -1, err
		}
		writer.Flush()
	}

	if outputOptions.Download {
		file := output.NewFileWriter(in.URL, outputOptions)

		if err := printer.PrintDownload(resp.ContentLength, file.Filename()); err != nil {
			return -1, err
		}
		writer.Flush()

		if err = file.Download(resp); err != nil {
			return -1, err
		}
	} else {
		if outputOptions.PrintResponseBody {
			if err := printer.PrintBody(resp.Body, resp.Header.Get("Content-Type")); err != nil {
				return -1, err
			}
		}
	}

	return resp.StatusCode, nil
}
