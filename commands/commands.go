package commands

import laravel "go.laravel.com"

var All = []laravel.Command{
	&RelayOutbox{},
	&WorkFanout{},
	&PruneOutbox{},
	&CreateTopic{},
}
