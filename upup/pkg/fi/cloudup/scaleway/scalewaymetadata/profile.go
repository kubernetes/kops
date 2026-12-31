/*
Copyright 2022 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package scalewaymetadata

import (
	"errors"
	"fmt"
	"os"

	"github.com/scaleway/scaleway-sdk-go/scw"
	k8serrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/kops/upup/pkg/fi"
)

func getScalewayProfile() (*scw.Profile, error) {
	profileName := os.Getenv(scw.ScwActiveProfileEnv)

	config, err := scw.LoadConfig()
	if err != nil {
		var notFound *scw.ConfigFileNotFoundError
		if profileName == "" && errors.As(err, &notFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("loading Scaleway config file: %w", err)
	}

	// The v1 SDK looked up profiles.<name> even for "default". The v2 SDK treats
	// "default" as the root profile, so keep reading the legacy entry when present.
	if profileName == scw.DefaultProfileName {
		if legacy, ok := config.Profiles[scw.DefaultProfileName]; ok {
			return scw.MergeProfiles(&config.Profile, legacy), nil
		}
	}

	profile, err := config.GetActiveProfile()
	if err != nil {
		return nil, fmt.Errorf("could not find Scaleway profile %q: %w", profileName, err)
	}
	return profile, nil
}

func checkCredentials(accessKey, secretKey, projectID string) []error {
	errList := []error(nil)
	if accessKey == "" {
		errList = append(errList, fmt.Errorf("SCW_ACCESS_KEY has to be set"))
	}
	if secretKey == "" {
		errList = append(errList, fmt.Errorf("SCW_SECRET_KEY has to be set"))
	}
	if projectID == "" {
		errList = append(errList, fmt.Errorf("SCW_DEFAULT_PROJECT_ID has to be set"))
	}
	return errList
}

func CreateValidScalewayProfile() (*scw.Profile, error) {
	// If the profile is REDACTED, we're running integration tests so no need to return any credentials
	if profileName := os.Getenv(scw.ScwActiveProfileEnv); profileName == "REDACTED" {
		return &scw.Profile{}, nil
	}

	profileFromConfig, err := getScalewayProfile()
	if err != nil {
		return nil, err
	}
	if profileFromConfig == nil {
		profileFromConfig = &scw.Profile{}
	}

	// Environment variables override values from the config file.
	profile := scw.MergeProfiles(profileFromConfig, scw.LoadEnvProfile())

	// We check that the profile has an access key, a secret key and a default project ID
	if errList := checkCredentials(fi.ValueOf(profile.AccessKey), fi.ValueOf(profile.SecretKey), fi.ValueOf(profile.DefaultProjectID)); errList != nil {
		errMsg := k8serrors.NewAggregate(errList).Error()
		if scwProfileName := os.Getenv(scw.ScwActiveProfileEnv); scwProfileName != "" {
			errMsg += fmt.Sprintf(" in profile %q", scwProfileName)
		} else {
			errMsg += " in a Scaleway profile or as an environment variable"
		}
		return nil, fmt.Errorf("%s", errMsg)
	}

	return profile, nil
}
